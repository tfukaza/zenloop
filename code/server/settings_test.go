package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/client"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk/model"
)

type settingsModel struct {
	id       string
	generate func(context.Context, model.Request) (model.Response, error)
}

func (m settingsModel) ModelID() string             { return m.id }
func (m settingsModel) ImageInputFormats() []string { return []string{"image/png"} }
func (m settingsModel) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	return m.generate(ctx, req)
}

func TestCommittedSettingsAndReload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	t.Setenv("ZLC_SETTINGS_TEST_KEY", "key-value-sentinel")

	cfg := testProjectConfig(t, "token", fakeModel{}, "")
	path := filepath.Join(cfg.WorkingDir, ".zenloop", "config.yaml")
	writeConfig := func(modelID string, images bool, calls int, hibernate string, pending int) {
		t.Helper()
		source := fmt.Sprintf(`session:
  idle_hibernate_after: %s
  queue_limits: {max_pending: %d}
  clients:
    fixture: {provider: openai, connection: {credential: {source: env, variable: ZLC_SETTINGS_TEST_KEY}}}
mcp:
  servers:
    fixture:
      url: https://example.test/mcp
      headers: {Authorization: mcp-header-sentinel}
root:
  model: {client: fixture, id: %s}
  images: %t
  limits: {max_model_calls: %d, tool_timeout: 3s}
  system_prompt: prompt-content-sentinel
  compaction: {enabled: false}
`, hibernate, pending, modelID, images, calls)
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig("initial", false, 2, "150ms", 17)
	var bindingCalls, mcpCalls, modelCalls atomic.Int32
	entered, finish := make(chan struct{}), make(chan struct{})
	var release sync.Once
	releaseModel := func() { release.Do(func() { close(finish) }) }
	cfg.ResolveModel = func(_ context.Context, config code.ModelDefinition) (model.Model, error) {
		bindingCalls.Add(1)
		return settingsModel{id: config.ID, generate: func(ctx context.Context, _ model.Request) (model.Response, error) {
			switch call := modelCalls.Add(1); {
			case call == 1 && config.ID == "initial":
				close(entered)
				select {
				case <-ctx.Done():
					return model.Response{}, ctx.Err()
				case <-finish:
				}
			case call == 2 && config.ID == "updated":
			default:
				t.Errorf("unexpected model invocation %d with %q", call, config.ID)
				return model.Response{}, errors.New("unexpected model invocation")
			}
			return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
		}}, nil
	}
	cfg.OpenMCP = func(context.Context, code.MCPConfig, string) (code.MCPCatalog, func() error, error) {
		mcpCalls.Add(1)
		return snapshotCatalog{}, nil, nil
	}
	s, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	handler := s.Handler()
	checkPrivacy := func(raw []byte) {
		t.Helper()
		for _, sentinel := range []string{"key-value-sentinel", "mcp-header-sentinel", "prompt-content-sentinel"} {
			if strings.Contains(string(raw), sentinel) {
				t.Errorf("settings exposed %q", sentinel)
			}
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/settings") {
			captured := httptest.NewRecorder()
			handler.ServeHTTP(captured, r)
			checkPrivacy(captured.Body.Bytes())
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(captured.Code)
			_, _ = io.Copy(w, captured.Body)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer func() {
		releaseModel()
		server.Close()
	}()
	c, err := client.New(api.Ready{URL: server.URL, Version: api.Version}, cfg.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	unauthenticated := httptest.NewRecorder()
	handler.ServeHTTP(unauthenticated, httptest.NewRequest("GET", api.Prefix+"/settings", nil))
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("settings requires authorization: %d", unauthenticated.Code)
	}
	project, err := c.ProjectSettings(ctx)
	if err != nil || project.IdleHibernateAfter != "150ms" || project.MaxPendingOperations != 17 || len(project.Models) != 1 || project.Models[0].Model != "initial" || len(project.Credentials) != 1 || project.Credentials[0].State != "set" {
		t.Fatalf("project settings: %+v, %v", project, err)
	}
	if bindingCalls.Load() != 0 || mcpCalls.Load() != 0 {
		t.Fatal("project inspection bound agents or MCP")
	}

	session, err := c.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	read := func(wantModel string, wantImages bool, wantCalls int) {
		t.Helper()
		v, err := c.AgentSettings(ctx, session.ID, session.RootAgentID)
		if err != nil || v.Model != wantModel || v.Images != wantImages || v.MaxModelCalls != wantCalls || v.ToolTimeout != "3s" {
			t.Fatalf("agent settings: %+v, %v", v, err)
		}
	}
	read("initial", false, 2)
	if bindingCalls.Load() != 1 || mcpCalls.Load() != 1 {
		t.Fatal("agent inspection rebound clients")
	}
	started, err := c.Start(ctx, session.ID, session.RootAgentID, api.MessageInput{Text: "first"})
	if err != nil || started.TaskID == "" {
		t.Fatalf("start: %+v, %v", started, err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	writeConfig("updated", true, 4, "9s", 99)
	pending := make(chan error, 1)
	go func() {
		_, err := c.ReloadSettings(ctx, session.ID, session.RootAgentID)
		pending <- err
	}()
	read("initial", false, 2)
	select {
	case err := <-pending:
		t.Fatalf("reload returned before active assignment finished: %v", err)
	default:
	}
	releaseModel()
	select {
	case err := <-pending:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	read("updated", true, 4)
	writeConfig("invalid", false, -1, "9s", 99)
	if _, err := c.ReloadSettings(ctx, session.ID, session.RootAgentID); !isSettingsStatus(err, http.StatusUnprocessableEntity) {
		t.Fatalf("invalid reload: %v", err)
	}
	read("updated", true, 4)

	agentResidency := func() string {
		t.Helper()
		v, err := c.Session(ctx, session.ID)
		if err != nil || len(v.Agents) != 1 {
			t.Fatalf("session inspection: %+v %v", v, err)
		}
		return v.Agents[0].Residency
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for agentResidency() != "hibernated" {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	read("updated", true, 4)
	if agentResidency() != "hibernated" {
		t.Fatal("inspection hydrated agent")
	}
	if err := c.CloseSession(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	saved, err := s.store.Get(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	setup, _, cleanup, err := codeyaml.OpenSession(ctx, codeyaml.SessionConfig{
		WorkingDir: cfg.WorkingDir, ResolveModel: cfg.ResolveModel,
	}, codeyaml.OpenOptions{Recipe: saved.Recipe, OpenMCP: cfg.OpenMCP})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if setup.Config.Hibernation.IdleTimeout != 150*time.Millisecond || setup.Config.QueueLimits.MaxPending != 17 {
		t.Fatalf("reload changed restored construction-time settings: %+v", setup.Config)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	read("updated", true, 4)
	if _, err := c.ReloadSettings(ctx, session.ID, session.RootAgentID); !isSettingsStatus(err, http.StatusConflict) {
		t.Fatalf("saved reload: %v", err)
	}
	if modelCalls.Load() < 1 || modelCalls.Load() > 2 || bindingCalls.Load() != 3 || mcpCalls.Load() != 2 {
		t.Fatalf("unexpected execution: model=%d binding=%d MCP=%d", modelCalls.Load(), bindingCalls.Load(), mcpCalls.Load())
	}
}

func isSettingsStatus(err error, status int) bool {
	var response *client.Error
	return errors.As(err, &response) && response.Status == status
}
