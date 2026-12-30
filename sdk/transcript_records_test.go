package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/work"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

type transcriptModel struct{}

func (transcriptModel) ModelID() string { return "test" }

func (transcriptModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
}

type modelFunc func(context.Context, model.Request) (model.Response, error)

func (modelFunc) ModelID() string { return "test" }

func (f modelFunc) Generate(ctx context.Context, request model.Request) (model.Response, error) {
	return f(ctx, request)
}

func TestTranscriptFlushFailurePreservesAcceptedEdits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		empty bool
		edit  func(*ContextEditor, []MessageID) error
	}{
		{"append to empty window", true, func(e *ContextEditor, ids []MessageID) error { _, err := e.AppendUser("uncommitted"); return err }},
		{"append", false, func(e *ContextEditor, ids []MessageID) error { _, err := e.AppendUser("uncommitted"); return err }},
		{"insert", false, func(e *ContextEditor, ids []MessageID) error {
			_, err := e.InsertUserBefore(ids[0], "uncommitted")
			return err
		}},
		{"remove", false, func(e *ContextEditor, ids []MessageID) error { return e.Remove(ids[0]) }},
		{"select", false, func(e *ContextEditor, ids []MessageID) error { return e.Select(ids[1]) }},
		{"move before", false, func(e *ContextEditor, ids []MessageID) error { return e.MoveBefore(ids[1], ids[0]) }},
		{"move to end", false, func(e *ContextEditor, ids []MessageID) error { return e.MoveToEnd(ids[0]) }},
		{"select units", false, func(e *ContextEditor, ids []MessageID) error { return e.SelectUnits(ids[1]) }},
		{"remove units", false, func(e *ContextEditor, ids []MessageID) error { return e.RemoveUnits(ids[0]) }},
		{"move unit", false, func(e *ContextEditor, ids []MessageID) error { return e.MoveUnitBefore(ids[1], ids[0]) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session, err := NewSession(context.Background(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{TranscriptDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close(context.Background()) })
			if err := session.EditContext(context.Background(), func(ctx ContextEditContext) error {
				e := ctx.Editor
				if tc.empty {
					return nil
				}
				if _, err := e.AppendUser("retained first"); err != nil {
					return err
				}
				_, err := e.AppendUser("retained second")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			before := session.ContextWindow()
			ids := make([]MessageID, before.Len())
			for i, message := range before.All() {
				ids[i] = message.ID
			}
			if err := session.transcript.file.Close(); err != nil {
				t.Fatal(err)
			}
			err = session.EditContext(context.Background(), func(ctx ContextEditContext) error { e := ctx.Editor; return tc.edit(e, ids) })
			if err == nil {
				t.Fatal("failed transcript write accepted the edit")
			}
			want := []string{"retained second"}
			switch tc.name {
			case "append to empty window":
				want = []string{"uncommitted"}
			case "append":
				want = []string{"retained first", "retained second", "uncommitted"}
			case "insert":
				want = []string{"uncommitted", "retained first", "retained second"}
			case "move before", "move to end", "move unit":
				want = []string{"retained second", "retained first"}
			}
			var got []string
			for _, message := range session.History().All() {
				got = append(got, message.Text())
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("accepted edits: got %q want %q", got, want)
			}
			if _, err := session.StartInputTask(UserMessage{Text: "must reject"}); err != ErrAgentFailed {
				t.Fatalf("failed agent admitted work: %v", err)
			}
		})
	}
}

func TestTranscriptFailureKeepsEarlierEdits(t *testing.T) {
	session, err := NewSession(context.Background(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{TranscriptDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	err = session.EditContext(context.Background(), func(ctx ContextEditContext) error {
		editor := ctx.Editor
		if _, err := editor.AppendUser("successfully recorded"); err != nil {
			return err
		}
		if err := session.transcript.file.Close(); err != nil {
			return err
		}
		_, err := editor.AppendUser("must not commit")
		return err
	})
	if err == nil {
		t.Fatal("failed transcript write accepted the edit")
	}
	history := session.History()
	if history.Len() != 2 || history.At(0).Text() != "successfully recorded" || history.At(1).Text() != "must not commit" {
		t.Fatalf("later failure discarded an earlier edit: %+v", history)
	}
}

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
	run, err := session.StartInputTask(UserMessage{Text: "count this work"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := run.Wait(context.Background())
	if err == nil || run.Status() != work.Failed {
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
	if _, err := sender.Send(t.Context(), session.inbox.ID(), messaging.Outgoing{Body: "delivery-marker"}); err != nil {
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
	task, err := session.StartInputTask(UserMessage{Text: "question"})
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

func TestTranscriptFileClosesWithSession(t *testing.T) {
	session, err := NewSession(context.Background(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{TranscriptDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	file := session.transcript.file
	if _, err := file.Stat(); err != nil {
		t.Fatalf("transcript was not open: %v", err)
	}
	if err := session.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("transcript remained open after session close: %v", err)
	}
	if err := session.Close(context.Background()); err != nil {
		t.Fatalf("repeated close: %v", err)
	}
}

func TestBlockedTranscriptWriteAllowsInspectionAndShutdownDeadline(t *testing.T) {
	for _, mode := range []string{"idle edit", "run"} {
		t.Run(mode, func(t *testing.T) {
			session, err := NewSession(context.Background(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{TranscriptDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = session.Close(ctx)
			})
			if err := session.EditContext(context.Background(), func(ctx ContextEditContext) error {
				e := ctx.Editor
				_, err := e.AppendUser("retained before blocked write")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = reader.Close()
				_ = writer.Close()
			})
			if err := session.transcript.file.Close(); err != nil {
				t.Fatal(err)
			}
			session.transcript.file = writer
			session.transcript.buffer = nil
			completed := make(chan error, 1)
			payload := strings.Repeat("blocked transcript payload ", 1<<16)
			if mode == "idle edit" {
				go func() {
					completed <- session.EditContext(context.Background(), func(ctx ContextEditContext) error {
						e := ctx.Editor
						_, err := e.AppendUser(payload)
						return err
					})
				}()
			} else {
				run, err := session.StartInputTask(UserMessage{Text: payload})
				if err != nil {
					t.Fatal(err)
				}
				go func() { _, err := run.Wait(context.Background()); completed <- err }()
			}
			if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(reader, make([]byte, 1)); err != nil {
				t.Fatalf("transcript writer did not start: %v", err)
			}
			observed := make(chan ContextWindow, 1)
			go func() { observed <- session.ContextWindow() }()
			select {
			case window := <-observed:
				if window.Len() != 1 || window.At(0).Message.Text() != "retained before blocked write" {
					t.Fatal("uncommitted message entered inspection snapshot")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("blocked transcript I/O prevented inspection")
			}
			closeCtx, cancelClose := context.WithTimeout(context.Background(), 25*time.Millisecond)
			defer cancelClose()
			closed := make(chan error, 1)
			go func() { closed <- session.Close(closeCtx) }()
			select {
			case err := <-closed:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("close ignored pending transcript work: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("close could not observe its deadline during transcript I/O")
			}
			if _, err := writer.Stat(); err != nil {
				t.Fatalf("close released file before pending work finished: %v", err)
			}
			drained := make(chan error, 1)
			go func() { _, err := io.Copy(io.Discard, reader); drained <- err }()
			joinCtx, cancelJoin := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelJoin()
			if err := session.Close(joinCtx); err != nil {
				t.Fatalf("close after releasing writer: %v", err)
			}
			select {
			case err := <-completed:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("shutdown did not cancel owned work: %v", err)
				}
			case <-joinCtx.Done():
				t.Fatal("owned work did not finish")
			}
			if _, err := writer.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("joined session retained transcript file: %v", err)
			}
			select {
			case err := <-drained:
				if err != nil {
					t.Fatal(err)
				}
			case <-joinCtx.Done():
				t.Fatal("transcript reader did not finish after file close")
			}
			if err := session.Close(joinCtx); err != nil {
				t.Fatalf("repeated joined close: %v", err)
			}
		})
	}
}

func TestTranscriptCloseFailureStillClosesWorkspace(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/input", []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	session, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{WorkingDir: dir, TranscriptDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	files := session.session.files
	if err := session.transcript.file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := session.Close(context.Background()); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("close did not report transcript error: %v", err)
	}
	if f, err := files.OpenRead("input"); !errors.Is(err, os.ErrClosed) {
		if f != nil {
			_ = f.Close()
		}
		t.Fatalf("workspace remained open after transcript failure: %v", err)
	}
}
