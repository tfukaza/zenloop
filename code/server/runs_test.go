package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/client"
	"github.com/tfukaza/zenloop/sdk/model"
)

type runModel func(context.Context, model.Request) (model.Response, error)

func (runModel) ModelID() string { return "fake" }
func (m runModel) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	return m(ctx, req)
}

func TestRunSubmissionIsIdempotentAcrossDisconnectAndRestart(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var calls atomic.Int32

	fixture := runModel(func(_ context.Context, req model.Request) (model.Response, error) {
		calls.Add(1)
		text := req.Messages().At(req.Messages().Len() - 1).Text()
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
		!strings.Contains(string(result.Steps[0].Result), "first result") || len(result.Steps[0].TaskIDs) != 1 ||
		len(result.Steps[1].TaskIDs) != 1 {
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
