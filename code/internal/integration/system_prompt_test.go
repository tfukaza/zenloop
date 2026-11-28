package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestMercurySessionUsesSystemRole(t *testing.T) {
	var requests atomic.Int32
	var preparedPrompt atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var body struct {
			Messages []struct{ Role, Content string }
			Tools    []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			http.Error(w, "bad JSON", http.StatusBadRequest)
			return
		}
		if len(body.Messages) != 2 || body.Messages[0].Role != "system" || body.Messages[0].Content != preparedPrompt.Load() || body.Messages[1].Role != "user" || body.Messages[1].Content != "user task" {
			t.Errorf("system prompt was not sent as a separate system message: %+v", body.Messages)
		} else {
			assertNativeSystemPrompt(t, body.Messages[0].Content, "behavioral guidance")
		}
		if len(body.Tools) != 1 {
			t.Errorf("native tools missing: %s", body.Tools)
		}
		fmt.Fprint(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}]}`)
	}))
	defer server.Close()
	m, err := bindInceptionModel(inception.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: server.URL, HTTPClient: server.Client()}, inception.ModelConfig{Model: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := sdk.NewSession(ctx, &sdk.Agent{

		Tools: []tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "echo", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}}},
		Callbacks: sdk.AgentCallbacks{
			SystemPrompt: sdk.StaticSystemPrompt("behavioral guidance"),
			BeforeModel: []sdk.BeforeModelCallback{func(ctx sdk.ModelRequestContext) error {
				preparedPrompt.Store(ctx.Request.Request().SystemPrompt())
				return nil
			}},
		}, Parameters: agentctx.AgentParameters{Model: m},
	}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	err = session.Start("user task")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
}
