package background_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/background"
	"github.com/tfukaza/zenloop/sdk/work"
)

type controlledWork struct {
	done     chan struct{}
	canceled bool
	kind     work.Kind
}

func (w *controlledWork) ID() string            { return "own" }
func (w *controlledWork) Done() <-chan struct{} { return w.done }
func (w *controlledWork) Cancel()               { w.canceled = true }
func (w *controlledWork) Snapshot() work.Info {
	return work.Info{ID: "own", Kind: w.kind, Status: work.Running}
}

type ownController struct{ w *controlledWork }

func (c ownController) List() []work.Info                    { return []work.Info{c.w.Snapshot()} }
func (c ownController) Lookup(id string) (work.Handle, bool) { return c.w, id == "own" }
func TestBackgroundToolsBundleAndPolicy(t *testing.T) {
	a, b := background.BackgroundTools(), background.BackgroundTools()
	if len(a) != 4 || len(b) != 4 {
		t.Fatal("bundle size")
	}
	a[0] = nil
	if b[0] == nil {
		t.Fatal("bundle slice shared")
	}
	for _, v := range b {
		wrapped, err := tool.WithExecution(v, tool.ExecutionOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tool.WithExecution(wrapped, tool.ExecutionOptions{Mode: tool.BackgroundOnly}); err == nil {
			t.Fatal("double wrapper bypass")
		}
		for _, mode := range []tool.ExecutionMode{tool.BackgroundOnly, tool.ModelChoice} {
			if _, err := tool.WithExecution(v, tool.ExecutionOptions{Mode: mode}); err == nil {
				t.Fatal("management control accepted background policy")
			}
		}
	}
}
func TestBackgroundControls(t *testing.T) {
	w := &controlledWork{done: make(chan struct{}), kind: work.ToolKind}
	ctx := tool.Context{Context: t.Context(), Work: ownController{w}}
	if _, err := (background.WaitTool{}).Execute(ctx, json.RawMessage(`{"tool_run_id":"other"}`)); err == nil {
		t.Fatal("accepted foreign handle")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	waiting := ctx
	waiting.Context = canceled
	if _, err := (background.WaitTool{}).Execute(waiting, json.RawMessage(`{"tool_run_id":"own"}`)); err == nil || w.canceled {
		t.Fatal("wait cancellation changedwork")
	}
	close(w.done)
	if _, err := (background.WaitAgent{}).Execute(ctx, json.RawMessage(`{"agent_id":"own"}`)); err == nil {
		t.Fatal("wrong kindaccepted")
	}
	if _, err := (background.WaitTool{}).Execute(ctx, json.RawMessage(`{"tool_run_id":"own"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := (background.ListBackground{}).Execute(ctx, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := (background.CancelBackground{}).Execute(ctx, json.RawMessage(`{"id":"own"}`)); err != nil || !w.canceled {
		t.Fatal("cancel failed")
	}
}
