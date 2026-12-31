//go:build darwin || linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestSavedSessionSurvivesWorkerCrash(t *testing.T) {
	if testing.Short() {
		t.Skip("worker subprocess")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	binary := filepath.Join(t.TempDir(), "zlc")
	if out, err := exec.CommandContext(ctx, "go", "build", "-tags", "zenloop_openai", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build worker: %v\n%s", err, out)
	}

	const first = "persist this conversation"
	const applied = "interrupt after application"
	const queued = "retain this queued input"
	const resumed = "continue after crash"
	const replay = "opaque-durable-signature"
	const toolPrompt = "invoke a gated tool"
	const postTool = "continue after interrupted tool"
	const toolCall = "gated-call"
	enteredTool, releaseTool := make(chan struct{}, 1), make(chan struct{})
	var releaseOnce sync.Once
	unblockTool := func() { releaseOnce.Do(func() { close(releaseTool) }) }
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case enteredTool <- struct{}{}:
		default:
			t.Error("tool was invoked again")
		}
		<-releaseTool
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(func() { unblockTool(); gate.Close() })
	gateURL, err := url.Parse(gate.URL)
	if err != nil {
		t.Fatal(err)
	}
	toolCommand := fmt.Sprintf(`exec 3<>/dev/tcp/127.0.0.1/%s
printf 'GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n' >&3
IFS= read -r _ <&3`, gateURL.Port())
	var pixels bytes.Buffer
	if err := png.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	imageData := base64.StdEncoding.EncodeToString(pixels.Bytes())
	wantImageURL := []byte("data:image/png;base64," + imageData)
	requests := make(chan []byte, 12)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read provider request: %v", err)
			return
		}
		if r.URL.Path != "/responses" || r.Header.Get("Authorization") != "Bearer session-fixture-key" {
			t.Errorf("unexpected provider request: %s", r.URL.Path)
			http.Error(w, "unexpected provider request", 400)
			return
		}
		select {
		case requests <- input:
		default:
			t.Error("unexpected extra provider request")
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case bytes.Contains(input, []byte(postTool)):
			if bytes.Contains(input, []byte(toolCall)) || !bytes.Contains(input, []byte(replay)) {
				t.Errorf("follow-up included incomplete tool call or lost provider replay: %s", input)
			}
		case bytes.Contains(input, []byte(toolPrompt)):
			arguments, _ := json.Marshal(map[string]string{"command": toolCommand})
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","name":"bash","status":"completed","call_id":%q,"arguments":%q}]}`, toolCall, arguments)
			return
		case bytes.Contains(input, []byte(resumed)):
			if bytes.Count(input, []byte(applied)) != 1 || bytes.Contains(input, []byte(queued)) || !bytes.Contains(input, []byte(replay)) || !bytes.Contains(input, wantImageURL) {
				t.Errorf("provider follow-up lost replay or the image, or reapplied input: %s", input)
			}
		case bytes.Contains(input, []byte(applied)):
			if !bytes.Contains(input, wantImageURL) {
				t.Errorf("original provider request lost image: %s", input)
			}
			<-r.Context().Done()
			return
		case !bytes.Contains(input, []byte(first)):
			t.Errorf("unexpected assignment: %s", input)
		}
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"reasoning","id":"kept","summary":[],"encrypted_content":%q},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"durable reply"}]}]}`, replay)
	}))
	t.Cleanup(provider.Close)

	waitRequest := func(want string) {
		t.Helper()
		select {
		case body := <-requests:
			if !bytes.Contains(body, []byte(want)) {
				t.Fatalf("provider received %s, want %q", body, want)
			}
		case <-ctx.Done():
			t.Fatalf("waiting for provider request %q: %v", want, ctx.Err())
		}
	}
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("session:\n  clients: {fixture: {provider: openai, base_url: %q, connection: {credential: {source: env, variable: OPENAI_API_KEY}}}}\nroot:\n  model: {client: fixture, id: fake, input_context_window_tokens: 10000}\n  compaction: {enabled: false}\n  images: true\n  tools: [bash]\n", provider.URL)
	if err := os.WriteFile(filepath.Join(project, ".zenloop/config.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "session-fixture-key")
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())

	command := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, binary, args...)
		var diagnostics bytes.Buffer
		cmd.Stderr = &diagnostics
		output, err := cmd.Output()
		if err != nil {
			t.Fatalf("zlc %q: %v\n%s", args, err, diagnostics.Bytes())
		}
		return output
	}
	var result struct {
		ID         string `json:"session_id"`
		Text       string `json:"text"`
		ModelCalls int    `json:"model_calls"`
	}
	output := command("--save", "--cwd", project, "--json", "-p", first)
	if err := json.Unmarshal(output, &result); err != nil || result.ID == "" || result.Text != "durable reply" || result.ModelCalls != 1 {
		t.Fatalf("saved assignment: %s, %v", output, err)
	}
	waitRequest(first)
	id := result.ID
	var saved []struct {
		ID string `json:"id"`
	}
	output = command("sessions", "--cwd", project, "--json")
	if err := json.Unmarshal(output, &saved); err != nil || len(saved) != 1 || saved[0].ID != id {
		t.Fatalf("saved sessions: %s, %v", output, err)
	}

	if err := os.Remove(filepath.Join(project, ".zenloop/config.yaml")); err != nil {
		t.Fatal(err)
	}

	const sessions = "/api/v1/sessions"
	path := sessions + "/" + id
	agentPath := path + "/agents/" + id
	worker, stop := startDurableWorker(t, ctx, binary, project)
	alias := filepath.Join(t.TempDir(), "project-alias")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, binary, "sessions", "--cwd", alias).CombinedOutput(); err == nil || !bytes.Contains(out, []byte("store is busy")) {
		t.Fatalf("a second process opened the canonical project store: %q, %v", out, err)
	}
	request := func(method, path, body string, status int, out any) {
		t.Helper()
		brokerTestRequest(t, ctx, worker, method, path, body, status, out)
	}
	var before api.AgentDetail
	request("GET", agentPath, "", 200, &before)
	if before.Agent.ID != id || len(before.Messages) != 2 || bytes.Contains(before.Messages[1].Message, []byte(replay)) {
		t.Fatalf("unexpected saved history: %+v", before)
	}
	type restoreResult struct {
		code    int
		session api.Session
		err     error
	}
	barrier := make(chan struct{})
	restored := make(chan restoreResult, 2)
	for range 2 {
		go func() {
			<-barrier
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, worker.url+path+"/restore", strings.NewReader("{}"))
			if err != nil {
				restored <- restoreResult{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer broker-test")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				restored <- restoreResult{err: err}
				return
			}
			defer resp.Body.Close()
			out := restoreResult{code: resp.StatusCode}
			if resp.StatusCode == 200 {
				out.err = json.NewDecoder(resp.Body).Decode(&out.session)
			} else if resp.StatusCode != 409 {
				raw, _ := io.ReadAll(resp.Body)
				out.err = fmt.Errorf("restore status %d: %s", resp.StatusCode, raw)
			}
			restored <- out
		}()
	}
	close(barrier)
	var loaded api.Session
	var successes, conflicts int
	for range 2 {
		out := <-restored
		if out.err != nil {
			t.Fatal(out.err)
		}
		switch out.code {
		case 200:
			successes++
			loaded = out.session
		case 409:
			conflicts++
		default:
			t.Fatalf("restore status %d", out.code)
		}
	}
	var agents []api.ProjectAgent
	request("GET", "/api/v1/agents", "", 200, &agents)
	if successes != 1 || conflicts != 1 || loaded.ID != id || loaded.RootAgentID != id ||
		len(agents) != 1 || agents[0].ID != id {
		t.Fatalf("concurrent restore: %d successful, %d conflicting, loaded=%+v, agents=%+v", successes, conflicts, loaded, agents)
	}
	var appliedReceipt, queuedReceipt api.Receipt
	imageInput := fmt.Sprintf(`{"content":[{"text":%q},{"image":{"mime_type":"image/png","data":%q}}]}`, applied, imageData)
	request("POST", agentPath+"/messages", imageInput, 202, &appliedReceipt)
	waitRequest(applied)
	request("POST", agentPath+"/messages", fmt.Sprintf(`{"text":%q,"urgency":"normal"}`, queued), 202, &queuedReceipt)
	stop(true)

	worker, stop = startDurableWorker(t, ctx, binary, project)
	var state api.Session
	request("GET", path, "", 200, &state)
	var current api.Receipt
	request("GET", path+"/operations/"+appliedReceipt.OperationID, "", 200, &current)
	if current.Status != "applied" {
		t.Fatalf("applied receipt: %+v", current)
	}
	interrupted := false
	for _, agent := range state.Agents {
		if agent.ID == state.RootAgentID && agent.Task != nil && agent.Task.Outcome != nil && agent.Task.Outcome.Code == "interrupted" {
			interrupted = true
		}
	}
	if !interrupted {
		t.Fatalf("applied task was not retained as interrupted: %+v", state.Agents)
	}

	var pending api.Receipt
	request("GET", path+"/operations/"+queuedReceipt.OperationID, "", 200, &pending)
	if pending.Status != "interrupted" || pending.Input == nil || pending.Input.Text != queued {
		t.Fatalf("pending receipt lost input: %+v", pending)
	}
	var after api.AgentDetail
	request("GET", agentPath, "", 200, &after)
	if len(after.InterruptedMessages) != 1 || after.InterruptedMessages[0].ID != queuedReceipt.OperationID ||
		after.InterruptedMessages[0].Text != queued {
		t.Fatalf("interrupted input is not discoverable: %+v", after.InterruptedMessages)
	}
	if len(after.Messages) != len(before.Messages)+1 || after.Messages[0].ID != before.Messages[0].ID || !bytes.Contains(after.Messages[2].Message, []byte(applied)) {
		t.Fatalf("interrupted history: %+v", after.Messages)
	}
	var storedMessage struct {
		Content []model.ContentPart `json:"content"`
	}
	if err := json.Unmarshal(after.Messages[2].Message, &storedMessage); err != nil {
		t.Fatal(err)
	}
	parts := storedMessage.Content
	if len(parts) != 2 || parts[0].Text != applied || parts[1].Image.MIMEType() != "image/png" || !bytes.Equal(parts[1].Image.Bytes(), pixels.Bytes()) {
		t.Fatalf("saved input lost ordered image bytes or text: %+v", parts)
	}
	request("POST", path+"/restore", "{}", 200, &loaded)
	var retained api.Receipt
	request("GET", path+"/operations/"+queuedReceipt.OperationID, "", 200, &retained)
	if retained.Status != "interrupted" || retained.Input == nil || retained.Input.Text != queued {
		t.Fatalf("restore did not persist interrupted input: %+v", retained)
	}
	select {
	case unexpected := <-requests:
		t.Fatalf("inspection or restore executed a model request: %s", unexpected)
	default:
	}
	stop(false)

	result.ID = ""
	output = command("resume", "--cwd", project, "--session", id, "--json", "-p", resumed)
	if err := json.Unmarshal(output, &result); err != nil || result.ID != id || result.Text != "durable reply" || result.ModelCalls != 1 {
		t.Fatalf("resume assignment: %s, %v", output, err)
	}
	waitRequest(resumed)

	worker, stop = startDurableWorker(t, ctx, binary, project)
	request("POST", path+"/restore", "{}", 200, &loaded)
	var started api.Started
	request("POST", agentPath+"/start", fmt.Sprintf(`{"text":%q}`, toolPrompt), 202, &started)
	waitRequest(toolPrompt)
	select {
	case <-enteredTool:
	case <-ctx.Done():
		t.Fatalf("waiting for tool entry: %v", ctx.Err())
	}
	stop(true)
	unblockTool()

	worker, stop = startDurableWorker(t, ctx, binary, project)
	request("GET", path, "", 200, &state)
	var foundTask bool
	for _, agent := range state.Agents {
		if agent.ID == started.AgentID && agent.Task != nil && agent.Task.Outcome != nil && agent.Task.Outcome.Code == "interrupted" {
			foundTask = true
			break
		}
	}
	if !foundTask {
		t.Fatalf("gated tool's task was not retained as interrupted: %+v", state.Agents)
	}
	request("POST", path+"/restore", "{}", 200, &loaded)
	var followup api.Started
	request("POST", agentPath+"/start", fmt.Sprintf(`{"text":%q}`, postTool), 202, &followup)
	waitRequest(postTool)
	waitBrokerTestAgent(t, ctx, worker, path, followup.AgentID)
	stop(false)
	select {
	case <-enteredTool:
		t.Fatal("interrupted tool was executed a second time")
	default:
	}
	select {
	case unexpected := <-requests:
		t.Fatalf("unexpected additional model request: %s", unexpected)
	default:
	}
}

func startDurableWorker(t *testing.T, ctx context.Context, binary, project string) (brokerTestWorker, func(bool)) {
	t.Helper()
	cmd := exec.CommandContext(ctx, binary, "serve", "--cwd", project)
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
	var cleanup sync.Once
	stop := func(kill bool) {
		t.Helper()
		cleanup.Do(func() {
			if kill {
				if err := cmd.Process.Kill(); err != nil {
					t.Errorf("kill worker: %v", err)
				}
				// Keep stdin open until the worker exits so EOF cannot trigger graceful shutdown.
				_ = cmd.Wait()
				return
			}
			_ = in.Close()
			if err := cmd.Wait(); err != nil {
				t.Errorf("worker shutdown: %v", err)
			}
		})
	}
	t.Cleanup(func() { stop(true) })
	if _, err := io.WriteString(in, "{\"token\":\"broker-test\"}\n"); err != nil {
		t.Fatal(err)
	}
	var ready api.Ready
	if err := json.NewDecoder(bufio.NewReader(out)).Decode(&ready); err != nil || ready.URL == "" || ready.Version != 1 {
		t.Fatalf("worker readiness: %+v, %v", ready, err)
	}
	return brokerTestWorker{url: strings.TrimSuffix(ready.URL, "/")}, stop
}
