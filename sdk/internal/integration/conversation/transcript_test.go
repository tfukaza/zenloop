package conversation_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestTranscriptRecordsOriginalsAndStructuralEdits(t *testing.T) {
	const first = "first-original-payload"
	const second = "second-original-payload"
	const inserted = "inserted-original-payload"
	const prompt = "run-original-payload"
	const answer = "assistant-original-payload"
	const notice = "request-only-notice-do-not-log"
	const guidance = "separate-system-guidance-do-not-log"
	const secret = "opaque-provider-replay-do-not-log"
	m := testkit.ModelFunc(func(ctx context.Context, request model.Request) (model.Response, error) {
		if request.Messages().Len() != 3 || request.Messages().At(0).Text() != second || request.Messages().At(1).Text() != prompt || request.Messages().At(2).Text() != "[System notice]\n"+notice || !strings.Contains(request.SystemPrompt(), "<system-prompt>\n"+guidance+"\n</system-prompt>") {
			return model.Response{}, fmt.Errorf("unexpected prepared request: %+v", request)
		}
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: answer, Replay: model.NewReplay("test", "test", "test", []model.JSON{model.NewJSON([]byte(`{"secret":"` + secret + `"}`))})}), StopReason: model.Complete}, nil
	})
	dir := t.TempDir()
	session, err := sdk.NewSession(context.Background(), &sdk.Agent{Callbacks: sdk.AgentCallbacks{
		SystemPrompt: sdk.StaticSystemPrompt(guidance),
		PrepareContext: func(sdk.ModelCallContext) (sdk.ContextPreparation, error) {
			return sdk.ContextPreparation{SystemNotices: []string{notice}}, nil
		},
	}, Parameters: agentctx.AgentParameters{Model: m},
	}, sdk.SessionConfig{

		TranscriptDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	var firstID, secondID, insertedID sdk.MessageID
	err = session.EditContext(context.Background(), func(ctx sdk.ContextEditContext) error {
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
	if err := session.Start(prompt); err != nil {
		t.Fatal(err)
	}
	if _, err = session.Wait(context.Background()); err != nil {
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
			Kind       string              `json:"kind"`
			Message    *sdk.ContextMessage `json:"message"`
			MessageIDs []sdk.MessageID     `json:"message_ids"`
			Before     sdk.MessageID       `json:"before"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		switch record.Kind {
		case "move":
			moved = reflect.DeepEqual(record.MessageIDs, []sdk.MessageID{secondID}) && record.Before == firstID
		case "select":
			selected = reflect.DeepEqual(record.MessageIDs, []sdk.MessageID{secondID})
		case "remove":
			removed = reflect.DeepEqual(record.MessageIDs, []sdk.MessageID{insertedID})
		case "insert":
			insertion = record.Message != nil && record.Message.ID == insertedID && record.Message.Message.Text() == inserted && record.Before == secondID
		}
	}
	if !moved || !selected || !removed || !insertion {
		t.Fatalf("missing structural edit data: move=%t select=%t remove=%t insert=%t", moved, selected, removed, insertion)
	}
}
