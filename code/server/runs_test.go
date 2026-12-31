package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/client"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type runModel func(context.Context, model.Request) (model.Response, error)

func (runModel) ModelID() string { return "fake" }
func (m runModel) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	return m(ctx, req)
}

func latestRunConversationMessage(req model.Request) model.Message {
	messages := req.Messages()
	for i := messages.Len() - 1; i >= 0; i-- {
		if message := messages.At(i); message.Role() != model.Developer {
			return message
		}
	}
	return model.Message{}
}

func TestRunSubmissionIsIdempotentAcrossDisconnectAndRestart(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var calls atomic.Int32

	fixture := runModel(func(_ context.Context, req model.Request) (model.Response, error) {
		calls.Add(1)
		text := latestRunConversationMessage(req).Text()
		if strings.Contains(text, "second") {
			return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{
				model.NewToolCall(model.ToolCallInput{ID: "running", Name: "bash", Arguments: json.RawMessage(`{"command":"echo started >> tool-starts; exec sleep 60"}`)}),
			}})}, nil
		}
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "first result"}), StopReason: model.Complete}, nil
	})
	cfg := testProjectConfig(t, "token", fixture, "defaults:\n  model: {id: fake}\n  tools: [bash]\n  compaction: {enabled: false}\n")
	write := func(path, body string) {
		t.Helper()
		path = filepath.Join(cfg.WorkingDir, ".zenloop", path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("agents/reviewer.md", "---\nname: reviewer\ndescription: Review\n---\nReview.")
	write("workflows/review.yaml", `
version: 1
kind: Workflow
name: review
inputs: {assignment: null}
steps:
  - name: first
    invoke: {definition: "agent:reviewer", instruction: first, inputs: {task: inputs.assignment}}
  - name: second
    invoke: {definition: "agent:reviewer", instruction: second}
output: {result: steps.second.text}
`)
	observing := make(chan struct{}, 4)
	open := func(parent context.Context) (*Server, *client.Client) {
		t.Helper()
		s, err := New(parent, cfg)
		if err != nil {
			t.Fatal(err)
		}
		handler := s.Handler()
		httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == api.Prefix+"/events" {
				observing <- struct{}{}
			}
			handler.ServeHTTP(w, r)
		}))
		c, err := client.New(api.Ready{URL: httpServer.URL, Version: api.Version}, cfg.Token)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close(); httpServer.Close(); _ = s.Close(context.Background()) })
		return s, c
	}
	firstWorker, stopFirst := context.WithCancel(ctx)
	defer stopFirst()
	s, c := open(firstWorker)
	marker := filepath.Join(cfg.WorkingDir, "tool-starts")
	waitForTool := func(want int) {
		t.Helper()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			data, err := os.ReadFile(marker)
			if err == nil && strings.Count(string(data), "started") == want {
				return
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatalf("tool did not start %d times: %s %v", want, data, err)
			}
		}
	}
	input := api.RunRequest{Workflow: "review", Assignment: "original"}
	type startedRun struct {
		run api.Run
		err error
	}
	replies := make(chan startedRun, 2)
	for range 2 {
		go func() {
			result, err := c.StartRun(ctx, "stable", input)
			replies <- startedRun{result, err}
		}()
	}
	a, b := <-replies, <-replies
	if a.err != nil || b.err != nil || a.run.ID == "" || a.run.ID != b.run.ID {
		t.Fatalf("duplicate submissions: %+v / %+v", a, b)
	}
	waitForTool(1)
	waitCtx, stopWait := context.WithCancel(ctx)
	defer stopWait()
	waitResult := make(chan error, 1)
	go func() { _, err := c.WaitRun(waitCtx, a.run.ID); waitResult <- err }()
	select {
	case <-observing:
	case <-ctx.Done():
		t.Fatal("waiter never connected to SSE")
	}
	stopWait()
	if err := <-waitResult; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter: %v", err)
	}
	active, err := c.Run(ctx, a.run.ID)
	if err != nil || active.Status != api.RunRunning {
		t.Fatalf("wait cancellation stopped the run: %+v %v", active, err)
	}
	changed := input
	changed.Assignment = "different"
	var rejected *client.Error
	if _, err := c.StartRun(ctx, "stable", changed); !errors.As(err, &rejected) || rejected.Status != http.StatusConflict {
		t.Fatalf("conflicting submission: %v", err)
	}
	stopFirst()
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	_, restarted := open(ctx)
	result, err := restarted.StartRun(ctx, "stable", input)
	if err != nil || result.ID != a.run.ID || result.Status != api.RunInterrupted || calls.Load() != 2 {
		t.Fatalf("restart repeated or lost run: %+v, %v, calls=%d", result, err, calls.Load())
	}
	if len(result.Steps) != 2 || result.Steps[0].Status != api.RunSucceeded ||
		!strings.Contains(string(result.Steps[0].Result), "first result") || len(result.Steps[0].AgentIDs) != 1 ||
		len(result.Steps[1].AgentIDs) != 1 {
		t.Fatalf("lost recorded steps: %+v", result.Steps)
	}
	observed, err := restarted.WaitRun(ctx, result.ID)
	if err != nil || observed.Status != api.RunInterrupted {
		t.Fatalf("wait after restart: %+v, %v", observed, err)
	}
	items, err := restarted.Runs(ctx)
	if err != nil || len(items) != 1 || items[0].ID != result.ID {
		t.Fatalf("list after restart: %+v, %v", items, err)
	}
	second, err := restarted.StartRun(ctx, "new", input)
	if err != nil || second.ID == result.ID {
		t.Fatalf("new submission: %+v %v", second, err)
	}
	waitForTool(2)
	if _, err := restarted.CancelRun(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	stopped, err := restarted.WaitRun(ctx, second.ID)
	if err != nil || stopped.Status != api.RunCanceled || stopped.Steps[0].Status != api.RunSucceeded {
		t.Fatalf("cancellation lost prior progress: %+v %v", stopped, err)
	}

}

func TestModelRunsFollowCallerLifecycle(t *testing.T) {
	for _, action := range []string{"foreground", "team", "background", "close", "restart", "disabled", "edited caller", "close during admission"} {
		t.Run(action, func(t *testing.T) {
			t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			gate, entered := make(chan struct{}), make(chan string, 2)
			var calls atomic.Int32
			caller := runModel(func(_ context.Context, req model.Request) (model.Response, error) {
				if action == "disabled" || action == "edited caller" {
					for i := range req.Tools().Len() {
						if strings.HasPrefix(req.Tools().At(i).Name(), "run_") {
							return model.Response{}, fmt.Errorf("disabled tool advertised: %s", req.Tools().At(i).Name())
						}
					}
					return modelRunText("disabled"), nil
				}
				last := latestRunConversationMessage(req)
				if last.Role() == model.Tool {
					result := last.ToolResults().At(0)
					if result.HasError() {
						return model.Response{}, fmt.Errorf("model run tool: %v", result.Error())
					}
					return modelRunText(result.Data().String()), nil
				}
				toolName, args := "run_definition", ""
				if id, ok := strings.CutPrefix(last.Text(), "inspect "); ok {
					toolName = "run_status"
					args = fmt.Sprintf(`{"run_id":%q,"wait":true}`, id)
				} else {
					if action == "team" {
						args = `{"team":"reviewers","assignment":"approved instruction"}`
					} else {
						args = fmt.Sprintf(`{"workflow":"review","background":%t}`, action != "foreground")
					}
				}
				return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{
					model.NewToolCall(model.ToolCallInput{ID: "provider-call", Name: toolName, Arguments: json.RawMessage(args)}),
				}})}, nil
			})
			cfg := testProjectConfig(t, "token", caller, "session:\n  model_runs:\n    root: [workflow:review, team:reviewers]\ndefaults:\n  model: {id: caller}\n  compaction: {enabled: false}\n")
			cfg.EnableModelRuns = action != "disabled"
			cfg.ResolveModel = func(_ context.Context, d code.ModelDefinition) (model.Model, error) {
				if d.ID == "caller" || d.ID == caller.ModelID() {
					return caller, nil
				}
				return runModel(func(ctx context.Context, req model.Request) (model.Response, error) {
					calls.Add(1)
					entered <- latestRunConversationMessage(req).Text()
					select {
					case <-gate:
						return modelRunText(d.ID), nil
					case <-ctx.Done():
						return model.Response{}, ctx.Err()
					}
				}), nil
			}
			write := func(path, data string) {
				t.Helper()
				path = filepath.Join(cfg.WorkingDir, ".zenloop", path)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if action == "foreground" {
				path := filepath.Join(cfg.WorkingDir, ".zenloop", "config.yaml")
				original, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				write("config.yaml", strings.Replace(string(original), "root:\n", "root:\n  subagents: []\n  capabilities: {subagents: {}}\n", 1))
			}
			write("agents/reviewer.md", "---\nname: reviewer\ndescription: Review\nmodel: {id: approved}\n---\nReview.")
			write("workflows/review.yaml", `version: 1
kind: Workflow
name: review
steps:
  - name: review
    invoke: {definition: "agent:reviewer", instruction: approved instruction}
output: {result: steps.review.text}
`)
			write("team/reviewers.yaml", `version: 1
kind: Team
name: reviewers
lead: lead
roles:
 - name: lead
   agent: agent:reviewer
   instruction: Review
`)
			open := func() (*Server, *client.Client) {
				t.Helper()
				s, err := New(ctx, cfg)
				if err != nil {
					t.Fatal(err)
				}
				httpServer := httptest.NewServer(s.Handler())
				c, err := client.New(api.Ready{URL: httpServer.URL, Version: api.Version}, cfg.Token)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { c.Close(); httpServer.Close(); _ = s.Close(context.Background()) })
				return s, c
			}
			admission := make(chan struct{})
			if action == "close during admission" {
				path := filepath.Join(cfg.WorkingDir, ".zenloop", "config.yaml")
				original, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				write("config.yaml", string(original)+"mcp:\n  servers:\n    example: {command: example}\n")
				var opens atomic.Int32
				cfg.OpenMCP = func(ctx context.Context, _ code.MCPConfig, _ string) (code.MCPCatalog, func() error, error) {
					if opens.Add(1) == 1 {
						return snapshotCatalog{}, nil, nil
					}
					close(admission)
					<-ctx.Done()
					return nil, nil, ctx.Err()
				}
			}
			s, c := open()
			session, err := c.Create(ctx)
			if err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			root := s.sessions[session.ID].session
			s.mu.Unlock()
			write("agents/reviewer.md", "---\nname: reviewer\ndescription: Review\nmodel: {id: edited}\n---\nEdited.")
			if action == "edited caller" {
				path := filepath.Join(cfg.WorkingDir, ".zenloop", "config.yaml")
				original, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				write("config.yaml", strings.Replace(string(original), "root:\n", "root:\n  system_prompt: Changed caller\n", 1))
				if _, err := c.ReloadSettings(ctx, session.ID, session.RootAgentID); err != nil {
					t.Fatal(err)
				}
			}
			err = root.Start("start run")
			task := root
			if err != nil {
				t.Fatal(err)
			}
			if action == "disabled" || action == "edited caller" {
				reply, err := task.Wait(ctx)
				if err != nil || reply.Text != "disabled" || calls.Load() != 0 {
					t.Fatalf("disabled caller: %+v (%v)", reply, err)
				}
				return
			}
			if action == "close during admission" {
				select {
				case <-admission:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if err := c.CloseSession(ctx, session.ID); err != nil {
					t.Fatal(err)
				}
				if list, err := c.Runs(ctx); err != nil || len(list) != 0 {
					t.Fatalf("canceled pre-admission published a run: %+v (%v)", list, err)
				}
				return
			}
			select {
			case prompt := <-entered:
				if !strings.Contains(prompt, "approved instruction") {
					t.Fatal(prompt)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if action == "foreground" || action == "team" {
				select {
				case <-task.Done():
					t.Fatal("foreground caller finished before its target")
				default:
				}
				close(gate)
			}
			reply, err := task.Wait(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				ID     string `json:"run_id"`
				Status api.RunStatus
				Text   string
				Output map[string]string
			}
			if err := json.Unmarshal([]byte(reply.Text), &result); err != nil || result.ID == "" {
				t.Fatalf("caller reply: %s (%v)", reply.Text, err)
			}
			if action == "foreground" || action == "team" {
				if action == "team" && (result.Status != api.RunSucceeded || result.Text != "approved") {
					t.Fatalf("team result: %+v", result)
				}
				if action == "foreground" && (result.Status != api.RunSucceeded || result.Output["result"] != "approved") {
					t.Fatalf("foreground result: %+v", result)
				}
				s.mu.Lock()
				runSession := s.sessions[result.ID].session
				s.mu.Unlock()
				if runSession.Closed() {
					t.Fatal("completed hosted run session closed before inspection")
				}

				return
			}
			if result.Status != api.RunRunning {
				t.Fatalf("expected active background run, got %+v", result)
			}
			run, err := c.Run(ctx, result.ID)
			if err != nil || run.Caller == nil || run.Caller.SessionID != session.ID || run.Caller.AgentID != session.RootAgentID || run.Caller.CallID == "" {
				t.Fatalf("committed caller: %+v (%v)", run, err)
			}
			if action == "background" {
				call := tool.Context{Context: ctx, CallID: run.Caller.CallID}
				role := approvedTestRole(t, cfg.WorkingDir)
				dispatch := s.modelRuns.Tools().Execute
				duplicate, err := dispatch(call, root, role, "run_definition", json.RawMessage(`{"workflow":"review","background":true}`))
				if err != nil || !strings.Contains(string(duplicate.Data), result.ID) || calls.Load() != 1 {
					t.Fatalf("duplicate admission: %s (%v), calls=%d", duplicate.Data, err, calls.Load())
				}
				if _, err := dispatch(call, root, role, "run_definition", json.RawMessage(`{"workflow":"review","inputs":{"different":true},"background":true}`)); err == nil {
					t.Fatal("accepted a changed request for the same call")
				}
				if _, err := dispatch(call, root, role, "run_definition", json.RawMessage(`{"team":"unapproved","background":true}`)); err == nil || !strings.Contains(err.Error(), "not approved") {
					t.Fatalf("unapproved request: %v", err)
				}
				child, err := root.Fork()
				if err != nil {
					t.Fatal(err)
				}
				args := fmt.Sprintf(`{"run_id":%q}`, result.ID)
				if _, err := dispatch(call, child, role, "run_status", json.RawMessage(args)); err == nil || !strings.Contains(err.Error(), "unknown run") {
					t.Fatalf("second agent read caller's run: %v", err)
				}
			}
			switch action {
			case "close":
				if err := c.CloseSession(ctx, session.ID); err != nil {
					t.Fatal(err)
				}
				run, err := c.Run(ctx, result.ID)
				if err != nil || run.Status != api.RunCanceled {
					t.Fatalf("caller close: %+v (%v)", run, err)
				}
			case "restart":
				if err := s.Close(ctx); err != nil {
					t.Fatal(err)
				}
				reopened, restarted := open()
				if _, err := restarted.Restore(ctx, session.ID); err != nil {
					t.Fatal(err)
				}
				reopened.mu.Lock()
				restoredRoot := reopened.sessions[session.ID].session
				reopened.mu.Unlock()
				duplicate, duplicateErr := reopened.modelRuns.Tools().Execute(tool.Context{Context: ctx, CallID: run.Caller.CallID}, restoredRoot, approvedTestRole(t, cfg.WorkingDir), "run_definition", json.RawMessage(`{"workflow":"review","background":true}`))
				if duplicateErr != nil || !strings.Contains(string(duplicate.Data), result.ID) || !strings.Contains(string(duplicate.Data), "interrupted") {
					t.Fatalf("recovered admission: %s (%v)", duplicate.Data, duplicateErr)
				}
				run, err := restarted.Run(ctx, result.ID)
				if err != nil || run.Status != api.RunInterrupted || calls.Load() != 1 {
					t.Fatalf("worker restart: %+v (%v), calls=%d", run, err, calls.Load())
				}
			case "background":
				close(gate)
				err := root.Start("inspect " + result.ID)
				followup := root
				if err != nil {
					t.Fatal(err)
				}
				reply, err := followup.Wait(ctx)
				if err != nil || !strings.Contains(reply.Text, `"result":"approved"`) {
					t.Fatalf("inspect result: %s (%v)", reply.Text, err)
				}
			}
		})
	}
}

func modelRunText(text string) model.Response {
	return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: text})}
}

func approvedTestRole(t *testing.T, project string) code.ModelRunRole {
	t.Helper()
	document, err := codeyaml.Load(t.Context(), project)
	if err != nil {
		t.Fatal(err)
	}
	role, err := document.ModelRunRole(code.ModelRunRole{})
	if err != nil {
		t.Fatal(err)
	}
	return role
}
