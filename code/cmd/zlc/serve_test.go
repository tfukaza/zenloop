package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestServeReadinessAndParentEOF(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	in, writer := io.Pipe()
	out, reader := io.Pipe()
	defer in.Close()
	defer out.Close()
	defer writer.Close()
	project := t.TempDir()
	done := make(chan error, 1)
	go func() { done <- runServe(t.Context(), []string{"--cwd", project}, in, reader, io.Discard) }()
	if _, err := io.WriteString(writer, "{\"token\":\"test-token\"}\n"); err != nil {
		t.Fatal(err)
	}
	var ready api.Ready
	if err := json.NewDecoder(out).Decode(&ready); err != nil {
		t.Fatal(err)
	}
	if ready.Version != 1 || ready.URL == "" {
		t.Fatalf("%+v", ready)
	}
	writer.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker outlived parent")
	}
}

func TestServeBrokerStartupFailure(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"empty opt-in", []string{"--broker-namespace="}, "broker requires"},
		{"missing namespace", []string{"--broker-socket", "/broker.sock"}, "broker requires"},
		{"mixed transports", []string{"--broker-namespace", "test", "--broker-socket", "/broker.sock", "--broker-endpoint", "https://localhost"}, "exactly one"},
		{"TLS with socket", []string{"--broker-namespace", "test", "--broker-socket", "/broker.sock", "--broker-ca", "ca.pem"}, "TLS options require"},
		{"partial TLS", []string{"--broker-namespace", "test", "--broker-endpoint", "https://localhost"}, "requires --broker-ca"},
		{"unavailable broker", []string{"--broker-namespace", "test", "--broker-socket", filepath.Join(t.TempDir(), "missing.sock")}, "start project messaging"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			input := strings.NewReader("{\"token\":\"test-token\"}\n")
			err := runServe(t.Context(), test.args, input, &stdout, io.Discard)
			if err == nil || !strings.Contains(err.Error(), test.want) || stdout.Len() != 0 {
				t.Fatalf("error = %v, stdout = %q; want %q and no readiness", err, stdout.String(), test.want)
			}
		})
	}
}
func TestServeRejectsRemoteListen(t *testing.T) {
	if err := runServe(context.Background(), []string{"--listen", "0.0.0.0:0"}, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("remote listener allowed")
	}
}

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
	newWorker := func(tools string) brokerTestWorker {
		t.Helper()
		project := t.TempDir()
		configDir := filepath.Join(project, ".zenloop")
		if err := os.Mkdir(configDir, 0700); err != nil {
			t.Fatal(err)
		}
		config := fmt.Sprintf("session:\n  work_queue: {disable_idle_wakeup: true}\n  clients: {fixture: {provider: openai, base_url: %q, connection: {credential: {source: env, variable: OPENAI_API_KEY}}}}\nroot:\n  model: {client: fixture, id: fake, input_context_window_tokens: 10000}\n  tools: [%s]\n", model.URL, tools)
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		return startBrokerTestWorker(t, ctx, zlc, project, socket)
	}
	a, b := newWorker("send_dm, publish, subscribe, list_channels"), newWorker("send_dm, publish, create_channel")
	const sessions = "/api/v1/sessions"
	create := func(worker brokerTestWorker, wantCount int) (api.Session, api.ProjectAgent) {
		t.Helper()
		var session api.Session
		brokerTestRequest(t, ctx, worker, "POST", sessions, "{}", 201, &session)
		var agents []api.ProjectAgent
		brokerTestRequest(t, ctx, worker, "GET", "/api/v1/agents", "", 200, &agents)
		if len(agents) != wantCount {
			t.Fatalf("directory has %d agents, want %d: %+v", len(agents), wantCount, agents)
		}
		for _, agent := range agents {
			if agent.ID == session.RootAgentID {
				return session, agent
			}
		}
		t.Fatalf("missing local root %s: %+v", session.RootAgentID, agents)
		return api.Session{}, api.ProjectAgent{}
	}
	aSession, aAgent := create(a, 1)
	bSession, bAgent := create(b, 1)
	var directory []api.ProjectAgent
	brokerTestRequest(t, ctx, a, "GET", "/api/v1/agents", "", 200, &directory)
	if len(directory) != 1 || directory[0].ID != aAgent.ID || aAgent.ID == bAgent.ID {
		t.Fatalf("expected distinct agents and local discovery: %+v, %+v", directory, bAgent)
	}

	run := func(worker brokerTestWorker, session api.Session, prompt string) brokerFixtureCall {
		t.Helper()
		input, _ := json.Marshal(api.MessageInput{Text: prompt})
		path := sessions + "/" + session.ID + "/agents/" + session.RootAgentID + "/start"
		var started api.Started
		brokerTestRequest(t, ctx, worker, "POST", path, string(input), 202, &started)
		waitBrokerTestAgent(t, ctx, worker, sessions+"/"+session.ID, started.AgentID)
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
	if denied := run(a, aSession, `fixture subscribe {"name":"review"}`); !strings.Contains(denied.toolError, messaging.ErrUnknownChannel.Error()) {
		t.Fatalf("default subscribe result: %+v", denied)
	} else if slices.Contains(denied.tools, "create_channel") {
		t.Fatalf("worker advertised unselected creation tool: %v", denied.tools)
	}
	subscription := run(b, bSession, `fixture create_channel {"name":"review"}`)
	channelID := subscription.data.ChannelID
	if channelID == "" || subscription.toolError != "" {
		t.Fatalf("create result: %+v", subscription)
	}
	found := run(a, aSession, "fixture list_channels {}")
	channels := found.data.Channels
	if found.toolError != "" || len(channels) != 1 || channels[0].ID != channelID || channels[0].Name != "review" || channels[0].OwnerID != bAgent.ID {
		t.Fatalf("cross-worker channel listing: %+v", found)
	}
	joined := run(a, aSession, `fixture subscribe {"name":"review"}`)
	if joined.toolError != "" || joined.data.ChannelID != channelID {
		t.Fatalf("join result: %+v, want channel %q", joined, channelID)
	}
	checkSend := func(from brokerTestWorker, fromSession api.Session, sender api.ProjectAgent, toSession api.Session, field, destination, body string) {
		t.Helper()
		name := "publish"
		if field == "agent_id" {
			name = "send_dm"
		}
		prompt := fmt.Sprintf(`fixture %s {%q:%q,"body":%q}`, name, field, destination, body)
		call := run(from, fromSession, prompt)
		if call.data.MessageID == "" || call.data.Queue != "" || call.data.ChannelID != "" || call.data.Recipients != 1 {
			t.Fatalf("publish receipt: %+v", call)
		}
		got := run(b, toSession, "fixture inspect "+body)
		prefix := fmt.Sprintf("[Message %s from %s to ", call.data.MessageID, sender.ID)
		count := 0
		for _, text := range got.texts {
			for _, message := range strings.Split(text, prefix)[1:] {
				queue, payload, valid := strings.Cut(message, "]\n")
				if valid && strings.HasPrefix(payload, body+"\n") &&
					(field == "agent_id" || queue == destination) {
					count++
				}
			}
		}
		if count != 1 {
			t.Fatalf("model input contains delivery %q %d times, want 1: %q", body, count, got.texts)
		}
	}
	checkSend(a, aSession, aAgent, bSession, "agent_id", bAgent.ID, "direct delivery")
	checkSend(a, aSession, aAgent, bSession, "channel_id", channelID, "channel delivery")
	var closed map[string]bool
	brokerTestRequest(t, ctx, a, "POST", sessions+"/"+aSession.ID+"/close", "{}", 200, &closed)
	brokerTestRequest(t, ctx, a, "GET", "/api/v1/agents", "", 200, &directory)
	if !closed["closed"] || len(directory) != 0 {
		t.Fatalf("closed session still listed: %+v", directory)
	}
	aSession, aAgent = create(a, 1)
	checkSend(a, aSession, aAgent, bSession, "agent_id", bAgent.ID, "delivery after session close")
	a.stop()
	peerSession, peerAgent := create(b, 2)
	checkSend(b, peerSession, peerAgent, bSession, "agent_id", bAgent.ID, "delivery after peer exit")
}

func waitBrokerTestAgent(t *testing.T, ctx context.Context, worker brokerTestWorker, path, agentID string) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var session api.Session
		brokerTestRequest(t, ctx, worker, "GET", path, "", 200, &session)
		for _, agent := range session.Agents {
			if agent.ID != agentID {
				continue
			}
			if agent.Task != nil && agent.Task.Outcome != nil {
				if agent.Task.Outcome.Error != "" {
					t.Fatalf("agent %s ended with error %s", agentID, agent.Task.Outcome.Error)
				}
				return
			}
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("waiting for agent %s: %v", agentID, ctx.Err())
		}
	}
}

func startBrokerTestWorker(t *testing.T, ctx context.Context, binary, project, socket string) brokerTestWorker {
	t.Helper()
	args := []string{"serve", "--cwd", project, "--broker-socket", socket, "--broker-namespace", "test"}
	cmd := exec.CommandContext(ctx, binary, args...)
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
	if err := json.NewDecoder(out).Decode(&ready); err != nil || ready.URL == "" || ready.Version != 1 {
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
	prompt    string
	texts     []string
	tools     []string
	toolError string
	data      struct {
		MessageID  string `json:"message_id"`
		Queue      string `json:"queue"`
		ChannelID  string `json:"channel_id"`
		Recipients int    `json:"recipients"`
		Channels   []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			OwnerID string `json:"owner_id"`
		} `json:"channels"`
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
		Tools []struct{ Name string }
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
	for _, tool := range request.Tools {
		call.tools = append(call.tools, tool.Name)
	}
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
	if result == "" {
		switch command {
		case "create_channel", "subscribe", "list_channels", "publish", "send_dm":
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","status":"completed","name":%q,"call_id":%q,"arguments":%q}]}`, command, call.prompt, args)
			return
		}
	}
	if result != "" {
		var envelope struct {
			Data  json.RawMessage
			Error *struct{ Message string }
		}
		if err := json.Unmarshal([]byte(result), &envelope); err != nil || envelope.Error == nil && json.Unmarshal(envelope.Data, &call.data) != nil {
			t.Errorf("invalid fixture tool result: %s", result)
			http.Error(w, "invalid tool result: "+result, 400)
			return
		}
		if envelope.Error != nil {
			call.toolError = envelope.Error.Message
		}
	}
	io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"observed"}]}]}`)
	select {
	case calls <- call:
	case <-r.Context().Done():
	}
}

func TestSettingsInspectReadsProjectWithoutBinding(t *testing.T) {
	t.Setenv("ZLC_SETTINGS_CLI_KEY", "credential-value-sentinel")
	project := t.TempDir()
	dir := filepath.Join(project, ".zenloop")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const configuration = `session:
  clients:
    fixture: {provider: openai, connection: {gateway: {url: "https://example.test/private-path-sentinel", credential: {source: env, variable: ZLC_SETTINGS_CLI_KEY}}}}
  work_limits: {max_background_tools: 8}
root:
  model: {id: local-choice}
  system_prompt: private-prompt-sentinel
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(configuration), 0600); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(project, ".agents", "skills", "invalid")
	if err := os.MkdirAll(skill, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("invalid metadata"), 0600); err != nil {
		t.Fatal(err)
	}
	prior := resolveModel
	t.Cleanup(func() { resolveModel = prior })
	resolveModel = func(context.Context, code.ModelDefinition) (model.Model, error) {
		t.Fatal("settings inspection constructed a model")
		return nil, nil
	}
	var output, diagnostics bytes.Buffer
	if err := run(t.Context(), []string{"settings", "inspect", "--cwd", project}, strings.NewReader(""), &output, &diagnostics); err != nil {
		t.Fatal(err)
	}
	var result api.ProjectSettings
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.MaxBackgroundTools != 8 || len(result.Models) != 1 || result.Models[0].Model != "local-choice" ||
		result.Models[0].Client != "fixture" || len(result.Credentials) != 1 || result.Credentials[0].State != "set" || result.Credentials[0].Route != "https://example.test" {
		t.Fatalf("settings inspection: %+v", result)
	}
	if strings.Contains(output.String()+diagnostics.String(), "sentinel") {
		t.Fatal("settings inspection disclosed credential or prompt data")
	}
}

func TestMCPUnconfiguredStartsNoConnections(t *testing.T) {
	catalog, close, err := openMCP(t.Context(), code.MCPConfig{}, t.TempDir())
	if err != nil || catalog != nil || close == nil {
		t.Fatalf("empty configuration: %v %v", catalog, err)
	}
	if err := close(); err != nil {
		t.Fatal(err)
	}
}
func TestMCPExcludedBuildRejectsConfiguration(t *testing.T) {
	if connectMCP != nil {
		t.Skip("MCP compiled in")
	}
	_, _, err := openMCP(context.Background(), code.MCPConfig{Servers: map[string]code.MCPServerConfig{"fixture": {Command: "python"}}}, t.TempDir())
	if err == nil {
		t.Fatal("excluded build accepted MCP config")
	}
}
