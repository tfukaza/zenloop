package sdk

import (
	"context"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

type transcriptAccountingModel struct{ failLog func() error }

func (transcriptAccountingModel) ModelID() string { return "test" }

func (m transcriptAccountingModel) Generate(context.Context, model.Request) (model.Response, error) {
	if err := m.failLog(); err != nil {
		return model.Response{}, err
	}
	return model.Response{
		Message:    model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "completed response"}),
		StopReason: model.Complete,
		Usage:      model.Usage{InputTokens: 23, OutputTokens: 9, TotalTokens: 32},
	}, nil
}

func TestTranscriptFailurePreservesCompletedModelAccounting(t *testing.T) {
	var session *Session
	var events []tracing.Event
	m := transcriptAccountingModel{failLog: func() error {
		return session.transcript.file.Close()
	}}
	var err error
	session, err = NewSession(context.Background(),
		&Agent{

			Callbacks: AgentCallbacks{}, Parameters: agentctx.AgentParameters{Model: m},
		}, withTraceConfig(SessionConfig{

			TranscriptDir: t.TempDir(),
		}, traceEvents(t, []func(traceObservation){func(ctx traceObservation) {
			event := ctx.Event
			events = append(events, event)
		}})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	run, err := StartTaskForTest(session, "count this work")
	if err != nil {
		t.Fatal(err)
	}
	result, err := run.Wait(context.Background())
	if err == nil || run.Status() != TaskFailed {
		t.Fatalf("transcript failure did not fail the run: %+v, %v", result, err)
	}
	if result.Text != "" || result.Output != nil {
		t.Fatalf("failed task published answer: %+v", result)
	}
	if result.ModelCalls != 1 || result.Usage.InputTokens != 23 || result.Usage.OutputTokens != 9 || result.Usage.TotalTokens != 32 || result.StopReason != model.Complete {
		t.Errorf("completed provider work lost from result: %+v", result)
	}
	wantKinds := []string{"task_start", "model_start", "model_end", "turn_end", "task_end"}
	if len(events) != len(wantKinds) {
		t.Fatalf("event kinds: %+v", events)
	}
	for i, kind := range wantKinds {
		if events[i].Kind != kind {
			t.Errorf("event %d = %s, want %s", i, events[i].Kind, kind)
		}
	}
	if eventUsage(events[2]).InputTokens != 23 || eventUsage(events[2]).OutputTokens != 9 || eventUsage(events[2]).TotalTokens != 32 {
		t.Errorf("model completion lost from events: %+v", events[2])
	}
}
