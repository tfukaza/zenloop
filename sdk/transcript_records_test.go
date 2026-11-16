package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

type transcriptModel struct{}

func (transcriptModel) ModelID() string { return "test" }

func (transcriptModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
}

type transcriptResponse func(context.Context, model.Request) (model.Response, error)

func (transcriptResponse) ModelID() string { return "test" }

func (f transcriptResponse) Generate(ctx context.Context, request model.Request) (model.Response, error) {
	return f(ctx, request)
}

func TestTranscriptRecordsOriginalsAndStructuralEdits(t *testing.T) {
	const first = "first-original-payload"
	const second = "second-original-payload"
	const inserted = "inserted-original-payload"
	const prompt = "run-original-payload"
	const answer = "assistant-original-payload"
	const notice = "request-only-notice-do-not-log"
	const guidance = "separate-system-guidance-do-not-log"
	const secret = "opaque-provider-replay-do-not-log"
	m := transcriptResponse(func(ctx context.Context, request model.Request) (model.Response, error) {
		if request.Messages().Len() != 3 || request.Messages().At(0).Text() != second || request.Messages().At(1).Text() != prompt || request.Messages().At(2).Text() != "[System notice]\n"+notice || !strings.Contains(request.SystemPrompt(), "<system-prompt>\n"+guidance+"\n</system-prompt>") {
			return model.Response{}, fmt.Errorf("unexpected prepared request: %+v", request)
		}
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: answer, Replay: model.NewReplay("test", "test", "test", []model.JSON{model.NewJSON([]byte(`{"secret":"` + secret + `"}`))})}), StopReason: model.Complete}, nil
	})
	dir := t.TempDir()
	session, err := NewSession(context.Background(), &Agent{Callbacks: AgentCallbacks{
		SystemPrompt: StaticSystemPrompt(guidance),
		PrepareContext: func(ModelCallContext) (ContextPreparation, error) {
			return ContextPreparation{SystemNotices: []string{notice}}, nil
		},
	}, Parameters: agentctx.AgentParameters{Model: m},
	}, SessionConfig{

		TranscriptDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	var firstID, secondID, insertedID MessageID
	err = session.EditContext(context.Background(), func(ctx ContextEditContext) error {
		editor := ctx.Editor
		var err error
		if firstID, err = editor.AppendUser(first); err != nil {
			return err
		}
		if secondID, err = editor.AppendUser(second); err != nil {
			return err
		}
		if err = editor.MoveBefore(secondID, firstID); err != nil {
			return err
		}
		if err = editor.Select(secondID); err != nil {
			return err
		}
		if insertedID, err = editor.InsertUserBefore(secondID, inserted); err != nil {
			return err
		}
		return editor.Remove(insertedID)
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := StartTaskForTest(session, prompt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = run.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	history := session.History()
	if history.Len() != 3 || history.At(0).Text() != second || history.At(1).Text() != prompt || history.At(2).Text() != answer {
		t.Fatalf("working history: %+v", history)
	}
	data, err := os.ReadFile(filepath.Join(dir, session.ID(), session.ID()+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, original := range []string{first, second, inserted, prompt, answer} {
		if count := strings.Count(text, original); count != 1 {
			t.Errorf("original %q recorded %d times, want once", original, count)
		}
	}
	for _, excluded := range []string{notice, guidance, secret} {
		if strings.Contains(string(text), excluded) {
			t.Errorf("transcript retained excluded input %q", excluded)
		}
	}
	var moved, selected, removed, insertion bool
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		var record struct {
			Kind       string          `json:"kind"`
			Message    *ContextMessage `json:"message"`
			MessageIDs []MessageID     `json:"message_ids"`
			Before     MessageID       `json:"before"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		switch record.Kind {
		case "move":
			moved = reflect.DeepEqual(record.MessageIDs, []MessageID{secondID}) && record.Before == firstID
		case "select":
			selected = reflect.DeepEqual(record.MessageIDs, []MessageID{secondID})
		case "remove":
			removed = reflect.DeepEqual(record.MessageIDs, []MessageID{insertedID})
		case "insert":
			insertion = record.Message != nil && record.Message.ID == insertedID && record.Message.Message.Text() == inserted && record.Before == secondID
		}
	}
	if !moved || !selected || !removed || !insertion {
		t.Fatalf("missing structural edit data: move=%t select=%t remove=%t insert=%t", moved, selected, removed, insertion)
	}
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
			if _, err := StartTaskForTest(session, "must reject"); err != ErrAgentFailed {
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
