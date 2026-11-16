package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestOpenAIInvalidOutputRoleStopsBeforeToolExecution(t *testing.T) {
	var requests, executions atomic.Int32
	client := &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
		r.Body.Close()
		requests.Add(1)
		body := `{"status":"completed","output":[{"type":"function_call","call_id":"call","name":"echo","arguments":"{}","status":"completed"},{"type":"message","role":"system","content":[{"type":"output_text","text":"unexpected guidance"}]}]}`
		return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(body))), nil
	})}
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "test"), BaseURL: "https://role.invalid/v1", HTTPClient: client}, openai.ModelConfig{Model: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewSession(t.Context(), &sdk.Agent{

		Tools: []tool.Tool{tooltest.Fixture{
			Spec: tool.Definition{Name: "echo", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()},
			Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				executions.Add(1)
				return tool.Text("called"), nil
			},
		}}, Parameters: agentctx.AgentParameters{Model: m},
	}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := session.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	err = session.Start("hello")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := session.Wait(ctx)
	var providerErr *sdk.ProviderError
	if !errors.As(err, &providerErr) || result.ModelCalls != 1 || requests.Load() != 1 || executions.Load() != 0 {
		t.Fatalf("invalid output escaped protocol boundary: result=%+v err=%v requests=%d executions=%d", result, err, requests.Load(), executions.Load())
	}
	history := session.History()
	if history.Len() != 2 || history.At(1).Replay().Empty() || history.At(1).ToolCalls().Len() != 1 || session.Snapshot().Status != sdk.AgentFailed {
		t.Fatalf("failed response was not retained: history=%+v status=%s", history, session.Snapshot().Status)
	}
	if err = session.Start("continue"); !errors.Is(err, sdk.ErrAgentFailed) {
		t.Fatalf("failed response remained resumable: %v", err)
	}
}
