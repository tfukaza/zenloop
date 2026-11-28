package sdk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestCheckpointRestoresReplayImagesAndIdentities(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	im, err := model.NewImage("image/png", encoded.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	input := sdk.UserMessage{Content: []model.ContentPart{{Text: "first prompt"}, {Image: im}}}
	replay := model.NewReplay("fixture", "test", "https://models.example.test/", []model.JSON{
		model.NewJSON([]byte(`{"type":"opaque","signature":"fixture signature","unknown":[1,2]}`)),
	})
	var calls atomic.Int32
	recipe := &sdk.Agent{Name: "root", Parameters: agentctx.AgentParameters{Images: true, Model: modelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		switch calls.Add(1) {
		case 1:
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "first answer", Replay: replay}), StopReason: model.Complete}, nil
		case 2:
			if strings.Contains(req.SystemPrompt(), "skills://") {
				return model.Response{}, errors.New("restore advertised an unassigned workspace skill")
			}
			messages := req.Messages()
			if messages.Len() != 4 {
				return model.Response{}, errors.New("resume request lost history")
			}
			if len(messages.At(0).Content()) != 2 || messages.At(0).Content()[1].Image != im {
				return model.Response{}, errors.New("resume request lost image")
			}
			if !messages.At(1).Replay().Equal(replay) || messages.At(2).Text() != "compaction marker" || messages.At(3).Text() != "continue" {
				return model.Response{}, errors.New("resume request lost replay, context edit, or explicit assignment")
			}
			return completion("continued"), nil
		default:
			return model.Response{}, errors.New("unexpected model call")
		}
	})}}
	var mu sync.Mutex
	var records [][]byte
	cfg := sdk.SessionConfig{WorkingDir: t.TempDir(), Checkpoint: func(checkpoint sdk.Checkpoint) error {
		data, err := json.Marshal(checkpoint)
		if err == nil {
			mu.Lock()
			records = append(records, data)
			mu.Unlock()
		}
		return err
	}}
	first, err := sdk.NewSession(t.Context(), recipe, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close(context.Background()) })
	op, err := first.Submit(t.Context(), sdk.Operation{Input: &input, Checkpoint: true})
	if err != nil {
		t.Fatal(err)
	}
	task, err := op.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := first.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := first.EditContext(t.Context(), func(edit sdk.ContextEditContext) error {
		_, err := edit.Editor.AppendUser("compaction marker")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	window := first.ContextWindow()
	if err := first.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	var saved sdk.RestoreState
	var firstAgent sdk.AgentCheckpoint
	var applied bool
	for _, data := range records {
		var record sdk.Checkpoint
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
		if record.Agent != nil {
			messages := firstAgent.Messages
			firstAgent = *record.Agent
			firstAgent.Messages = messages
		}
		if record.Context != nil {
			if record.Context.Replace {
				firstAgent.Messages = nil
			}
			firstAgent.Messages = append(firstAgent.Messages, record.Context.Messages...)
		}
		if record.Task != nil && record.Task.Status == sdk.TaskCompleted {
			saved.Tasks = append(saved.Tasks, *record.Task)
		}
		if receipt := record.Operation; receipt != nil && receipt.Status == "applied" {
			applied = true
			if receipt.ID != op.ID() || receipt.TaskID != task.ID() || record.Context == nil ||
				len(record.Context.Messages) != 1 || record.Context.Messages[0].Message.Content()[1].Image != im {
				t.Fatalf("inconsistent operation application checkpoint: %+v", receipt)
			}
		}
	}
	if !applied || len(saved.Tasks) != 1 || len(firstAgent.Messages) != window.Len() {
		t.Fatalf("incomplete restore state: applied=%t tasks=%d messages=%d", applied, len(saved.Tasks), len(firstAgent.Messages))
	}
	saved.Agents = []sdk.AgentCheckpoint{firstAgent}
	phase1File(t, cfg.WorkingDir, ".agents/skills/unassigned/SKILL.md", "---\nname: unassigned\ndescription: Unassigned\n---\nSkill instructions")
	restored, err := sdk.RestoreSession(t.Context(), recipe, cfg, saved)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close(context.Background()) })
	if restored.ID() != first.ID() || restored.Tasks()[0].ID() != task.ID() || calls.Load() != 1 {
		t.Fatalf("restore changed identity or ran an assignment: id=%q calls=%d", restored.ID(), calls.Load())
	}
	if !restored.ContextWindow().Equal(window) {
		t.Fatal("restore changed the context")
	}
	followup, err := restored.StartInputTask(sdk.UserMessage{Text: "continue"})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := followup.Wait(t.Context()); err != nil || result.Text != "continued" {
		t.Fatalf("continue: %+v, %v", result, err)
	}
}

func TestCheckpointFailureRejectsInputBeforeExecution(t *testing.T) {
	var calls atomic.Int32
	diskErr := errors.New("fixture journal failed")
	recipe := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		calls.Add(1)
		return completion("unexpected"), nil
	})}}
	cfg := sdk.SessionConfig{WorkingDir: t.TempDir(), Checkpoint: func(checkpoint sdk.Checkpoint) error {
		if checkpoint.Operation != nil {
			return diskErr
		}
		return nil
	}}
	session, err := sdk.NewSession(t.Context(), recipe, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	prompt := "this should not be admitted"
	op, err := session.Submit(t.Context(), sdk.Operation{Message: &prompt, Checkpoint: true})
	if op != nil || !errors.Is(err, sdk.ErrCheckpoint) || !errors.Is(err, diskErr) {
		t.Fatalf("admission returned handle=%v err=%v", op, err)
	}
	task, err := session.StartInputTask(sdk.UserMessage{Text: prompt})
	if task != nil || !errors.Is(err, diskErr) {
		t.Fatalf("start returned task=%v err=%v", task, err)
	}
	if err := session.Close(t.Context()); !errors.Is(err, diskErr) {
		t.Fatalf("close error = %v", err)
	}
	if calls.Load() != 0 || len(session.Tasks()) != 0 || session.ContextWindow().Len() != 0 {
		t.Fatal("failed admission changed execution or context")
	}
}

func TestCheckpointBindsEffectiveConfiguration(t *testing.T) {
	recipe := &sdk.Agent{Name: "durable", Parameters: agentctx.AgentParameters{SystemPrompt: "saved behavior", Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{}, errors.New("restore must not run inference")
	})}}
	var saved sdk.RestoreState
	cfg := sdk.SessionConfig{WorkingDir: t.TempDir(), Checkpoint: func(record sdk.Checkpoint) error {
		if record.Agent != nil {
			saved.Agents = []sdk.AgentCheckpoint{*record.Agent}
		}
		return nil
	}}
	session, err := sdk.NewSession(t.Context(), recipe, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	changed := *recipe
	changed.Parameters.SystemPrompt = "different behavior"
	if restored, err := sdk.RestoreSession(t.Context(), &changed, cfg, saved); err == nil {
		_ = restored.Close(t.Context())
		t.Fatal("restored an agent under a different effective system prompt")
	}
}
