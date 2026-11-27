package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/internal/tooltest"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestLoadToolsAcceptsImmediateNamesAndKeepsMixedFailuresAtomic(t *testing.T) {
	var executed atomic.Int32
	implementation := func(name string) tool.Tool {
		return tooltest.Fixture{Spec: tool.Definition{Name: name, Description: name, Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			executed.Add(1)
			return json.RawMessage(`{}`), nil
		}}
	}
	rounds := 0
	m := deferredModel(func(_ context.Context, r model.Request) (model.Response, error) {
		rounds++
		if !hasDeferred(r, "immediate") || hasDeferred(r, "beta") {
			return model.Response{}, fmt.Errorf("immediate or failed deferred exposure changed on round %d", rounds)
		}
		if rounds > 1 && !hasDeferred(r, "alpha") {
			return model.Response{}, fmt.Errorf("successful deferred load lost on round %d", rounds)
		}
		if rounds <= 4 && executed.Load() != 0 {
			return model.Response{}, fmt.Errorf("loading invoked business tool")
		}
		switch rounds {
		case 1:
			if hasDeferred(r, "alpha") {
				return model.Response{}, fmt.Errorf("deferred tool initially exposed")
			}
			return deferredBatch(deferredCall("mixed", "load_tools", `{"names":["immediate","alpha","immediate"]}`)), nil
		case 2:
			if r.Messages().At(r.Messages().Len() - 1).ToolResults().At(0).HasError() {
				return model.Response{}, fmt.Errorf("mixed immediate/deferred load rejected")
			}
			return deferredBatch(deferredCall("invalid", "load_tools", `{"names":["immediate","beta","unknown"]}`)), nil
		case 3:
			if !r.Messages().At(r.Messages().Len() - 1).ToolResults().At(0).HasError() {
				return model.Response{}, fmt.Errorf("mixed unknown load accepted")
			}
			return deferredBatch(deferredCall("idempotent", "load_tools", `{"names":["immediate"]}`)), nil
		case 4:
			if r.Messages().At(r.Messages().Len() - 1).ToolResults().At(0).HasError() {
				return model.Response{}, fmt.Errorf("immediate idempotent load rejected")
			}
			return deferredBatch(deferredCall("invoke-i", "immediate", `{}`), deferredCall("invoke-a", "alpha", `{}`)), nil
		case 5:
			return deferredComplete(), nil
		default:
			return model.Response{}, fmt.Errorf("unexpected model request %d", rounds)
		}
	})
	session, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{implementation("immediate")}, DeferredTools: []tool.Tool{implementation("alpha"), implementation("beta")}}, SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	if err := session.Start("mixed loading"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rounds != 5 || executed.Load() != 2 {
		t.Fatalf("model requests=%d business executions=%d", rounds, executed.Load())
	}
}
