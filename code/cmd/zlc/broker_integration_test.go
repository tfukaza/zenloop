package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/api"
)

type brokerTestWorker struct {
	url  string
	stop func()
}

func TestServeSharedBroker(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	valkey := os.Getenv("ZENLOOP_TEST_VALKEY_BINARY")
	if valkey == "" {
		t.Skip("set ZENLOOP_TEST_VALKEY_BINARY to run with the Code broker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	dir, err := os.MkdirTemp("/tmp", "zlc-broker-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	build := func(binary, target string, prefix ...string) {
		t.Helper()
		args := append(prefix, "build", "-o", binary, target)
		if output, err := exec.CommandContext(ctx, "go", args...).CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", target, err, output)
		}
	}
	zlc, broker := filepath.Join(dir, "zlc"), filepath.Join(dir, "zlc-broker")
	build(zlc, ".")
	build(broker, "./cli", "-C", "../../broker")
	socket := filepath.Join(dir, "broker.sock")
	service := exec.CommandContext(ctx, broker, "-socket", socket, "-valkey", valkey, "-data", filepath.Join(dir, "data"), "-namespace", "test")
	reader, err := service.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	service.Stderr = os.Stderr
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Process.Signal(os.Interrupt); _ = service.Wait() })
	readiness, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil || !strings.HasPrefix(readiness, "zlc-broker ready:") {
		t.Fatalf("broker startup: %q, %v", readiness, err)
	}

	modelCalls := make(chan brokerFixtureCall, 16)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveBrokerFixture(t, w, r, modelCalls)
	}))
	t.Cleanup(model.Close)
	t.Setenv("OPENAI_API_KEY", "local-fixture")
	newWorker := func() brokerTestWorker {
		t.Helper()
		project := t.TempDir()
		configDir := filepath.Join(project, ".zenloop")
		if err := os.Mkdir(configDir, 0700); err != nil {
			t.Fatal(err)
		}
		config := fmt.Sprintf("session:\n  delivery: {disable_idle_wakeup: true}\n  clients: {fixture: {provider: openai, base_url: %q, connection: {credential: {source: env, variable: OPENAI_API_KEY}}}}\nroot:\n  model: {client: fixture, id: fake, input_context_window_tokens: 10000}\n  tools: [publish, subscribe]\n", model.URL)
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		return startBrokerTestWorker(t, ctx, zlc, project, socket)
	}
	a, b := newWorker(), newWorker()
	const sessions = "/api/v2/sessions"
	create := func(worker brokerTestWorker, wantCount int) (api.Session, api.ProjectAgent) {
		t.Helper()
		var session api.Session
		brokerTestRequest(t, ctx, worker, "POST", sessions, "{}", 201, &session)
		var agents []api.ProjectAgent
		brokerTestRequest(t, ctx, worker, "GET", "/api/v2/agents", "", 200, &agents)
		if len(agents) != wantCount {
			t.Fatalf("directory has %d agents, want %d: %+v", len(agents), wantCount, agents)
		}
		for _, agent := range agents {
			if agent.ID == session.RootAgentID && agent.Inbox != "" {
				return session, agent
			}
		}
		t.Fatalf("missing local root %s: %+v", session.RootAgentID, agents)
		return api.Session{}, api.ProjectAgent{}
	}
	aSession, aAgent := create(a, 1)
	bSession, bAgent := create(b, 1)
	var directory []api.ProjectAgent
	brokerTestRequest(t, ctx, a, "GET", "/api/v2/agents", "", 200, &directory)
	if len(directory) != 1 || directory[0].ID != aAgent.ID || aAgent.ID == bAgent.ID {
		t.Fatalf("expected distinct agents and local discovery: %+v, %+v", directory, bAgent)
	}

	run := func(worker brokerTestWorker, session api.Session, prompt string) brokerFixtureCall {
		t.Helper()
		input, _ := json.Marshal(api.MessageInput{Text: prompt})
		path := sessions + "/" + session.ID + "/agents/" + session.RootAgentID + "/start"
		var started api.Started
		brokerTestRequest(t, ctx, worker, "POST", path, string(input), 202, &started)
		waitBrokerTestTask(t, ctx, worker, sessions+"/"+session.ID, started.TaskID)
		select {
		case call := <-modelCalls:
			if call.prompt != prompt {
				t.Fatalf("fixture handled %q, want %q", call.prompt, prompt)
			}
			return call
		case <-ctx.Done():
			t.Fatalf("waiting for fixture prompt %q: %v", prompt, ctx.Err())
			return brokerFixtureCall{}
		}
	}
	subscription := run(b, bSession, `fixture subscribe {"name":"review"}`)
	if subscription.data.Queue == "" {
		t.Fatalf("subscribe result: %+v", subscription)
	}
	checkSend := func(from brokerTestWorker, fromSession api.Session, sender api.ProjectAgent, toSession api.Session, queue, body string) {
		t.Helper()
		prompt := fmt.Sprintf(`fixture publish {"queue":%q,"body":%q}`, queue, body)
		call := run(from, fromSession, prompt)
		if call.data.MessageID == "" || call.data.Queue != queue || call.data.Recipients != 1 {
			t.Fatalf("publish receipt: %+v", call)
		}
		got := run(b, toSession, "fixture inspect "+body)
		want := fmt.Sprintf("[Message %s from %s to %s]\n%s\n", call.data.MessageID, sender.ID, queue, body)
		count := 0
		for _, text := range got.texts {
			count += strings.Count(text, want)
		}
		if count != 1 {
			t.Fatalf("model input contains delivery %q %d times, want 1: %q", want, count, got.texts)
		}
	}
	checkSend(a, aSession, aAgent, bSession, bAgent.Inbox, "direct delivery")
	checkSend(a, aSession, aAgent, bSession, subscription.data.Queue, "channel delivery")
	var closed map[string]bool
	brokerTestRequest(t, ctx, a, "POST", sessions+"/"+aSession.ID+"/close", "{}", 200, &closed)
	brokerTestRequest(t, ctx, a, "GET", "/api/v2/agents", "", 200, &directory)
	if !closed["closed"] || len(directory) != 0 {
		t.Fatalf("closed session still listed: %+v", directory)
	}
	aSession, aAgent = create(a, 1)
	checkSend(a, aSession, aAgent, bSession, bAgent.Inbox, "delivery after session close")
	a.stop()
	peerSession, peerAgent := create(b, 2)
	checkSend(b, peerSession, peerAgent, bSession, bAgent.Inbox, "delivery after peer exit")
}

func waitBrokerTestTask(t *testing.T, ctx context.Context, worker brokerTestWorker, path, taskID string) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var session api.Session
		brokerTestRequest(t, ctx, worker, "GET", path, "", 200, &session)
		for _, task := range session.Tasks {
			if task.ID != taskID {
				continue
			}
			switch task.Status {
			case "completed":
				return
			case "failed", "canceled":
				t.Fatalf("task %s ended with status %s", taskID, task.Status)
			}
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("waiting for task %s: %v", taskID, ctx.Err())
		}
	}
}

func startBrokerTestWorker(t *testing.T, ctx context.Context, binary, project, socket string) brokerTestWorker {
	t.Helper()
	cmd := exec.CommandContext(ctx, binary, "serve", "--cwd", project, "--broker-socket", socket, "--broker-namespace", "test")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := false
	stop := func() {
		t.Helper()
		if exited {
			return
		}
		exited = true
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("zlc serve exit: %v", err)
		}
	}
	t.Cleanup(stop)
	if _, err := io.WriteString(in, "{\"token\":\"broker-test\"}\n"); err != nil {
		t.Fatal(err)
	}
	var ready api.Ready
	if err := json.NewDecoder(out).Decode(&ready); err != nil || ready.URL == "" || ready.Version != api.Version {
		t.Fatalf("worker readiness: %+v, %v", ready, err)
	}
	return brokerTestWorker{url: ready.URL, stop: stop}
}

func brokerTestRequest(t *testing.T, ctx context.Context, worker brokerTestWorker, method, path, body string, status int, out any) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, worker.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer broker-test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != status {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s: status %d, body %s", method, path, resp.StatusCode, b)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

type brokerFixtureCall struct {
	prompt string
	texts  []string
	data   struct {
		MessageID  string `json:"message_id"`
		Queue      string `json:"queue"`
		Recipients int    `json:"recipients"`
	}
}

func serveBrokerFixture(t *testing.T, w http.ResponseWriter, r *http.Request, calls chan<- brokerFixtureCall) {
	if r.Header.Get("Authorization") != "Bearer local-fixture" {
		t.Error("model request missing fixture credentials")
		http.Error(w, "unexpected credentials", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/responses/input_tokens":
		io.WriteString(w, `{"input_tokens":100}`)
		return
	case "/responses":
	default:
		t.Errorf("unexpected model route: %s", r.URL.Path)
		http.NotFound(w, r)
		return
	}
	var request struct {
		Input []struct {
			Type, Role, Output string
			CallID             string `json:"call_id"`
			Content            json.RawMessage
		}
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Errorf("decode %s fixture request: %v", r.URL.Path, err)
		http.Error(w, err.Error(), 400)
		return
	}
	var call brokerFixtureCall
	var result string
	for _, item := range request.Input {
		var texts []string
		if len(item.Content) > 0 {
			var plain string
			var parts []struct{ Text string }
			switch {
			case json.Unmarshal(item.Content, &plain) == nil:
				texts = append(texts, plain)
			case json.Unmarshal(item.Content, &parts) == nil:
				for _, part := range parts {
					texts = append(texts, part.Text)
				}
			default:
				t.Errorf("unexpected fixture content: %s", item.Content)
				http.Error(w, "invalid fixture content", 400)
				return
			}
		}
		for _, text := range texts {
			call.texts = append(call.texts, text)
			if item.Role == "user" && strings.HasPrefix(text, "fixture ") {
				call.prompt, result = text, ""
			}
		}
		if item.Type == "function_call_output" && item.CallID == call.prompt {
			result = item.Output
		}
	}
	command, args, _ := strings.Cut(strings.TrimPrefix(call.prompt, "fixture "), " ")
	if call.prompt == "" {
		t.Errorf("unexpected input at %s: %q", r.URL.Path, call.texts)
		http.Error(w, "missing fixture prompt", 400)
		return
	}
	if (command == "subscribe" || command == "publish") && result == "" {
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","status":"completed","name":%q,"call_id":%q,"arguments":%q}]}`, command, call.prompt, args)
		return
	}
	if result != "" {
		var envelope struct {
			Data  json.RawMessage
			Error *struct{ Message string }
		}
		if err := json.Unmarshal([]byte(result), &envelope); err != nil || envelope.Error != nil || json.Unmarshal(envelope.Data, &call.data) != nil {
			t.Errorf("invalid fixture tool result: %s", result)
			http.Error(w, "invalid tool result: "+result, 400)
			return
		}
	}
	io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"observed"}]}]}`)
	select {
	case calls <- call:
	case <-r.Context().Done():
	}
}
