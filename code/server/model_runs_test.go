package server

import (
	"context"
	"encoding/json"
	"fmt"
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
				last := req.Messages().At(req.Messages().Len() - 1)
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
					entered <- req.Messages().At(req.Messages().Len() - 1).Text()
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
			task, err := root.StartAssignment("start run")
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
				followup, err := root.StartAssignment("inspect " + result.ID)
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
