package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
)

func TestTranscriptBuffersUntilFlush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	log := &transcriptLog{file: file}
	for i := range 100 {
		if err := log.write(transcriptRecord{Version: 1, SessionID: "session", AgentID: fmt.Sprint(i), contextMutation: contextMutation{Kind: "created"}}); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 0 {
		t.Fatalf("records escaped buffer: %d bytes", len(before))
	}
	if err := log.flush(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(after), "\n"); got != 100 {
		t.Fatalf("records=%d", got)
	}
	decoder := json.NewDecoder(strings.NewReader(string(after)))
	for i := range 100 {
		var record transcriptRecord
		if err := decoder.Decode(&record); err != nil || record.Version != 1 || record.SessionID != "session" || record.AgentID != fmt.Sprint(i) || record.Kind != "created" {
			t.Fatalf("record %d: %+v %v", i, record, err)
		}
	}
	if err := decoder.Decode(new(transcriptRecord)); err != io.EOF {
		t.Fatalf("extra record: %v", err)
	}
	if err := log.flush(); err != nil {
		t.Fatal(err)
	}
	final, err := os.ReadFile(path)
	if err != nil || string(final) != string(after) {
		t.Fatalf("flush duplicated records: %v", err)
	}
}

type transcriptCheckingBroker struct {
	messaging.Broker
	check func() error
}

func (b *transcriptCheckingBroker) Register(ctx context.Context, id string) (messaging.Agent, error) {
	a, err := b.Broker.Register(ctx, id)
	if err != nil {
		return nil, err
	}
	return transcriptCheckingAgent{Agent: a, check: func() error { return b.check() }}, nil
}

type transcriptCheckingAgent struct {
	messaging.Agent
	check func() error
}

func (a transcriptCheckingAgent) Consume(ctx context.Context, opts messaging.ReadOptions, save messaging.Handler) (int, error) {
	return a.Agent.Consume(ctx, opts, func(ctx context.Context, messages []messaging.Message) error {
		if err := save(ctx, messages); err != nil {
			return err
		}
		return a.check()
	})
}

func TestTranscriptDeliveryFlushedBeforeSaveAcknowledgment(t *testing.T) {
	b, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 4, MaxChannels: 4, MaxPendingMessages: 16, MaxPendingBytes: 16384, MaxInboxMessages: 8, MaxInboxBytes: 8192, MaxMessageBytes: 1024}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	checked := false
	broker := &transcriptCheckingBroker{Broker: b, check: func() error { return nil }}
	session, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{Messaging: broker, Delivery: DeliveryConfig{DisableIdleWakeup: true}, TranscriptDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	broker.check = func() error {
		data, err := os.ReadFile(session.transcript.path)
		if err == nil && !strings.Contains(string(data), "delivery-marker") {
			return errors.New("save acknowledged before transcript flush")
		}
		checked = true
		return err
	}
	sender, err := b.Register(t.Context(), "sender")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sender.Publish(t.Context(), session.inbox.Inbox(), messaging.Outgoing{Body: "delivery-marker"}); err != nil {
		t.Fatal(err)
	}
	if _, err := session.DeliverPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !checked {
		t.Fatal("delivery save did not run")
	}
}

func TestTranscriptTerminalCallbacksObserveFlushedRecords(t *testing.T) {
	var session *Session
	observed := make(chan error, 2)
	check := func() {
		data, err := os.ReadFile(session.transcript.path)
		if err == nil && (!strings.Contains(string(data), "done") || !strings.Contains(string(data), "token_count")) {
			err = fmt.Errorf("terminal callback saw incomplete transcript: %s", data)
		}
		observed <- err
	}
	var err error
	session, err = NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}, Callbacks: AgentCallbacks{
		AfterTask: []AfterTaskCallback{func(TaskResultContext) { check() }},
	}}, withTraceConfig(SessionConfig{TranscriptDir: t.TempDir()}, traceEvents(t, []func(traceObservation){func(c traceObservation) {
		if c.Event.Kind == "task_end" {
			check()
		}
	}})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	task, err := StartTaskForTest(session, "question")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-observed; err != nil {
			t.Fatal(err)
		}
	}
}

func TestTranscriptFlushFailureIsSticky(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "transcript"))
	if err != nil {
		t.Fatal(err)
	}
	log := &transcriptLog{file: file}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := log.write(transcriptRecord{Version: 1}); err != nil {
		t.Fatalf("small write should be buffered: %v", err)
	}
	failure := log.flush()
	if !errors.Is(failure, os.ErrClosed) {
		t.Fatalf("flush error: %v", failure)
	}
	if err := log.write(transcriptRecord{Version: 1}); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("write lost failure: %v", err)
	}
	if err := log.flush(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("flush lost failure: %v", err)
	}
}
