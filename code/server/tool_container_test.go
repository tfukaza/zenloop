package server

import (
	"context"
	"encoding/json"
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
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestOfflineWorkerSharesModelRunPlacement(t *testing.T) {
	image := os.Getenv("ZENLOOP_TOOL_CONTAINER_IMAGE")
	if image == "" {
		t.Skip("requires Docker integration")
	}
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	call := func(name, args string) model.Response {
		return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{
			model.NewToolCall(model.ToolCallInput{ID: "fixture", Name: name, Arguments: json.RawMessage(args)}),
		}})}
	}
	child := runModel(func(_ context.Context, req model.Request) (model.Response, error) {
		last := req.Messages().At(req.Messages().Len() - 1)
		if last.Role() != model.Tool {
			return call("bash", `{"command":"cat /tmp/zlc-scope-marker"}`), nil
		}
		result := last.ToolResults().At(0)
		if result.HasError() || !strings.Contains(result.Data().String(), "shared-marker") {
			return model.Response{}, fmt.Errorf("child did not see caller temp file")
		}
		return modelRunText("shared scope verified"), nil
	})
	root := runModel(func(_ context.Context, req model.Request) (model.Response, error) {
		last := req.Messages().At(req.Messages().Len() - 1)
		if last.Role() != model.Tool {
			return call("bash", `{"command":"printf shared-marker > /tmp/zlc-scope-marker"}`), nil
		}
		result := last.ToolResults().At(0)
		if result.HasError() {
			return model.Response{}, fmt.Errorf("tool failed: %s", result.Error().Message)
		}
		if result.Name() == "bash" {
			return call("run_definition", `{"team":"shared","assignment":"read caller marker"}`), nil
		}
		if !strings.Contains(result.Data().String(), "shared scope verified") {
			return model.Response{}, fmt.Errorf("expected a successful shared run")
		}
		return modelRunText("done"), nil
	})
	cfg := testProjectConfig(t, "token", root, "session:\n  model_runs:\n    root: [team:shared]\ndefaults:\n  model: {id: root}\n  tools: [bash]\n  compaction: {enabled: false}\n")
	cfg.EnableModelRuns, cfg.ToolContainerImage = true, image
	cfg.ResolveModel = func(_ context.Context, d code.ModelDefinition) (model.Model, error) {
		if d.ID == "child" {
			return child, nil
		}
		return root, nil
	}
	for path, body := range map[string]string{
		"agents/child.yaml": "version: 1\nkind: Agent\nname: child\nmodel: {id: child}\n",
		"team/shared.yaml":  "version: 1\nkind: Team\nname: shared\nlead: child\nroles:\n  - name: child\n    agent: agent:child\n    instruction: Inspect caller workspace\n",
	} {
		name := filepath.Join(cfg.WorkingDir, ".zenloop", path)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	httpServer := httptest.NewServer(s.Handler())
	defer httpServer.Close()
	c, err := client.New(api.Ready{URL: httpServer.URL, Version: api.Version}, cfg.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	settings, err := c.ProjectSettings(ctx)
	if err != nil || settings.ToolPlacement.Mode != "offline" || settings.ToolPlacement.ImageID == "" {
		t.Fatalf("placement: %+v %v", settings.ToolPlacement, err)
	}
	current, err := c.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	session := s.sessions[current.ID].session
	s.mu.Unlock()
	run, err := session.StartAssignment("run")
	if err != nil {
		t.Fatal(err)
	}
	done, err := run.Wait(ctx)
	if err != nil || done.Text != "done" {
		t.Fatalf("assignment: %+v %v", done, err)
	}
	children, err := c.Runs(ctx)
	if err != nil || len(children) != 1 {
		t.Fatalf("runs: %+v %v", children, err)
	}
	childSession, err := c.Session(ctx, children[0].SessionID)
	if err != nil {
		t.Fatal(err)
	}
	childSettings, err := c.AgentSettings(ctx, childSession.ID, childSession.RootAgentID)
	if err != nil || childSettings.ToolPlacement.OwnerSessionID != current.ID {
		t.Fatalf("child placement: %+v %v", childSettings, err)
	}
	if err := c.CloseSession(ctx, current.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Restore(ctx, childSession.ID); err == nil {
		t.Fatal("child restored independently")
	}
	if _, err := c.Restore(ctx, current.ID); err != nil {
		t.Fatalf("restore owner: %v", err)
	}
}

func TestOfflineProviderRoutesStayOnHost(t *testing.T) {
	image := os.Getenv("ZENLOOP_TOOL_CONTAINER_IMAGE")
	if image == "" {
		t.Skip("requires Docker integration")
	}
	for _, mode := range []string{"direct", "gateway"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
			t.Setenv("ZLC_OFFLINE_PROVIDER_KEY", "fixture-secret")
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			var approved, unexpected atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				approved.Add(1)
				if r.Header.Get("Authorization") != "Bearer fixture-secret" || !strings.HasSuffix(r.URL.Path, "/responses") {
					t.Error("wrong host provider contract")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"provider-ok"}]}]}`)
			}))
			defer provider.Close()
			alternate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { unexpected.Add(1) }))
			defer alternate.Close()
			clientYAML := func(url string) string {
				const credential = "{source: env, variable: ZLC_OFFLINE_PROVIDER_KEY}"
				if mode == "gateway" {
					return fmt.Sprintf("{provider: openai, connection: {gateway: {url: %q, credential: %s}}}", url, credential)
				}
				return fmt.Sprintf("{provider: openai, base_url: %q, connection: {credential: %s}}", url, credential)
			}
			configYAML := func(url string) string {
				return "session:\n  clients:\n    work: " + clientYAML(url) + "\ndefaults:\n  model: {id: fixture, client: work}\n  compaction: {enabled: false}\n"
			}
			project := t.TempDir()
			path := filepath.Join(project, ".zenloop", "config.yaml")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			write := func(body string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(configYAML(provider.URL))
			s, err := New(ctx, Config{WorkingDir: project, Token: "token", ToolContainerImage: image})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close(context.Background())
			current, closeScope, err := s.openSession(nil)
			if err != nil {
				t.Fatal(err)
			}
			defer closeScope()
			defer current.Close(context.Background())
			task, err := current.StartAssignment("model probe")
			if err != nil {
				t.Fatal(err)
			}
			result, err := task.Wait(ctx)
			if err != nil || result.Text != "provider-ok" {
				t.Fatalf("provider reply: %+v %v", result, err)
			}
			write(configYAML(alternate.URL))
			reload, err := current.Reload(ctx)
			if err == nil {
				_, err = reload.Wait(ctx)
			}
			if err == nil {
				t.Fatal("reload accepted changed provider route")
			}
			if _, cleanup, err := s.openSession(nil); err == nil {
				_ = cleanup()
				t.Fatal("provider routes changed during worker lifetime")
			}
			if approved.Load() != 1 || unexpected.Load() != 0 {
				t.Fatalf("provider calls: %d approved, %d changed", approved.Load(), unexpected.Load())
			}
		})
	}
}
