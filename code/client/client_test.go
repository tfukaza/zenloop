package client_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/client"
	"github.com/tfukaza/zenloop/code/server"
	"github.com/tfukaza/zenloop/sdk/model"
)

type fakeModel struct{}

func (fakeModel) ModelID() string { return "test" }
func (fakeModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "answer"}), StopReason: model.Complete}, nil
}

func TestClientReadsCommittedStateAfterReconnecting(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	project := t.TempDir()
	configDir := filepath.Join(project, ".zenloop")
	if err := os.Mkdir(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("root:\n  model: {id: test}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := server.New(ctx, server.Config{Token: "client-test", WorkingDir: project,
		ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return fakeModel{}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	httpServer := httptest.NewServer(s.Handler())
	defer httpServer.Close()
	c, err := client.New(api.Ready{Version: api.Version, URL: httpServer.URL}, "client-test")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	seen := errors.New("change observed")
	var initial api.Session
	err = c.Observe(ctx, func() error {
		initial, err = c.Create(ctx)
		return err
	}, func(event api.Changed) error {
		if event.SessionID != initial.ID {
			t.Fatalf("unexpected event %+v", event)
		}
		return seen
	})
	if !errors.Is(err, seen) {
		t.Fatal(err)
	}
	err = c.Observe(ctx, func() error {
		sessions, err := c.Sessions(ctx)
		if err != nil {
			return err
		}
		if len(sessions) != 1 || sessions[0].ID != initial.ID {
			t.Fatalf("unexpected sessions %+v", sessions)
		}
		return seen
	}, nil)
	if !errors.Is(err, seen) {
		t.Fatal(err)
	}
	_, err = c.Session(ctx, "unknown")
	var response *client.Error
	if !errors.As(err, &response) || response.Status != 404 {
		t.Fatalf("unexpected committed read error: %v", err)
	}
}

func TestClientRejectsUntrustedReadiness(t *testing.T) {
	for _, ready := range []api.Ready{
		{Version: api.Version, URL: "http://example.com:1234"},
		{Version: api.Version, URL: "http://127.0.0.1:1234?"},
		{Version: api.Version, URL: "http://127.0.0.1:1234/prefix"},
		{Version: api.Version + 1, URL: "http://127.0.0.1:1234"},
	} {
		if _, err := client.New(ready, "token"); err == nil {
			t.Fatalf("accepted invalid readiness %+v", ready)
		}
	}
}
