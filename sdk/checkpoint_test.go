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

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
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
	recipe := &sdk.Agent{Name: "root", Parameters: agentctx.AgentParameters{Images: true, Model: testkit.ModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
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
			return testkit.Completion("continued"), nil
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
	err = op.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Wait(t.Context()); err != nil {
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
			next := *record.Agent
			next.Messages = firstAgent.Messages
			if next.State == "" {
				next.State, next.Task = firstAgent.State, firstAgent.Task
			}
			firstAgent = next
		}
		if record.Context != nil {
			if record.Context.Replace {
				firstAgent.Messages = nil
			}
			firstAgent.Messages = append(firstAgent.Messages, record.Context.Messages...)
		}
		if receipt := record.Operation; receipt != nil && receipt.Status == "applied" {
			applied = true
			if receipt.ID != op.ID() || record.Context == nil ||
				len(record.Context.Messages) != 1 || record.Context.Messages[0].Message.Content()[1].Image != im {
				t.Fatalf("inconsistent operation application checkpoint: %+v", receipt)
			}
		}
	}
	if !applied || firstAgent.Task == nil || firstAgent.Task.Outcome == nil || firstAgent.Task.Outcome.Error != "" || len(firstAgent.Messages) != window.Len() {
		t.Fatalf("incomplete restore state: applied=%t task=%+v messages=%d", applied, firstAgent.Task, len(firstAgent.Messages))
	}
	saved.Agents = []sdk.AgentCheckpoint{firstAgent}
	testkit.WriteResourceFile(t, cfg.WorkingDir, ".agents/skills/unassigned/SKILL.md", "---\nname: unassigned\ndescription: Unassigned\n---\nSkill instructions")
	restored, err := sdk.RestoreSession(t.Context(), recipe, cfg, saved)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close(context.Background()) })
	if restored.ID() != first.ID() || calls.Load() != 1 {
		t.Fatalf("restore changed identity or ran an assignment: id=%q calls=%d", restored.ID(), calls.Load())
	}
	if !restored.ContextWindow().Equal(window) {
		t.Fatal("restore changed the context")
	}
	followup, err := restored.StartRunForTest(sdk.UserMessage{Text: "continue"})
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
	recipe := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		calls.Add(1)
		return testkit.Completion("unexpected"), nil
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
	op, err := session.Submit(t.Context(), sdk.Operation{Input: &sdk.UserMessage{Text: prompt}, Checkpoint: true})
	if op != nil || !errors.Is(err, sdk.ErrCheckpoint) || !errors.Is(err, diskErr) {
		t.Fatalf("admission returned handle=%v err=%v", op, err)
	}
	task, err := session.StartRunForTest(sdk.UserMessage{Text: prompt})
	if task != nil || !errors.Is(err, diskErr) {
		t.Fatalf("start returned task=%v err=%v", task, err)
	}
	if snap := session.Snapshot(); snap.State != sdk.AgentUnassigned {
		t.Fatalf("failed admission published a task: %+v", snap)
	}
	if err := session.Close(t.Context()); !errors.Is(err, diskErr) {
		t.Fatalf("close error = %v", err)
	}
	if calls.Load() != 0 || len(sdk.RunSlotForTest(session)) != 0 || session.ContextWindow().Len() != 0 {
		t.Fatal("failed admission changed execution or context")
	}
}

func TestCheckpointTaskOutcomesOnRestore(t *testing.T) {
	for _, tc := range []struct {
		name         string
		failCommit   bool
		wantLive     sdk.AgentState
		wantRestored sdk.AgentState
		wantTaskErr  error
	}{
		{"stopped", false, sdk.AgentStopped, sdk.AgentStopped, context.Canceled},
		{"interrupted", true, sdk.AgentFailed, sdk.AgentIdle, sdk.ErrTaskInterrupted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var saved sdk.RestoreState
			failure := errors.New("could not commit task completion")
			var calls atomic.Int32
			entered := make(chan struct{})
			recipe := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
				if calls.Add(1) != 1 {
					return testkit.Completion("resumed"), nil
				}
				close(entered)
				if tc.failCommit {
					return testkit.Completion("finished"), nil
				}
				return testkit.BlocksUntilCanceled(ctx, req)
			})}}
			var mu sync.Mutex
			cfg := sdk.SessionConfig{Checkpoint: func(change sdk.Checkpoint) error {
				mu.Lock()
				defer mu.Unlock()
				if change.Agent != nil && change.Agent.Task != nil && change.Agent.Task.Outcome != nil && change.Agent.Task.Outcome.Error == "" && tc.failCommit {
					return failure
				}
				if change.Agent != nil && change.Agent.State != "" {
					saved.Agents = []sdk.AgentCheckpoint{*change.Agent}
				}
				return nil
			}}
			root, err := sdk.NewSession(t.Context(), recipe, cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close(context.Background()) })
			task, err := startTask(root, "first")
			if err != nil {
				t.Fatal(err)
			}
			testkit.AwaitSignal(t, entered, "first model call")
			wantErr := failure
			if !tc.failCommit {
				task.Cancel()
				wantErr = context.Canceled
			}
			if _, err := task.Wait(t.Context()); !errors.Is(err, wantErr) {
				t.Fatalf("task error = %v, want %v", err, wantErr)
			}
			if got := root.Snapshot(); got.State != tc.wantLive {
				t.Fatalf("live agent after task exit: %+v", got)
			}
			_ = root.Close(t.Context())
			restored, err := sdk.RestoreSession(t.Context(), recipe, sdk.SessionConfig{}, saved)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = restored.Close(context.Background()) })
			if snap := restored.Snapshot(); snap.State != tc.wantRestored {
				t.Fatalf("restored agent: %+v", snap)
			}
			tasks := sdk.RunSlotForTest(restored)
			if _, err := restored.Wait(t.Context()); len(tasks) != 1 || !errors.Is(err, tc.wantTaskErr) || calls.Load() != 1 {
				t.Fatalf("restore changed the assignment or reran it: %v, calls=%d", tasks, calls.Load())
			}
			if tc.wantRestored == sdk.AgentStopped {
				if _, err := restored.Submit(t.Context(), sdk.Operation{Input: &sdk.UserMessage{Text: "queued"}}); !errors.Is(err, sdk.ErrAgentStopped) {
					t.Fatalf("stopped agent accepted input on restore: %v", err)
				}
			}
			resumed, err := startTask(restored, "resume")
			if err != nil {
				t.Fatal(err)
			}
			if result, err := resumed.Wait(t.Context()); err != nil || result.Text != "resumed" {
				t.Fatalf("resumed result: %+v, %v", result, err)
			}
		})
	}
}

// toolSessionModel is a model whose tool protocol binds its session.
type toolSessionModel struct {
	testkit.ModelFunc
	binding model.ToolSessionBinding
}

func (m toolSessionModel) ToolHooks() model.ToolHooks {
	return model.ToolHooks{ValidateToolSession: func() (model.ToolSessionBinding, error) { return m.binding, nil }}
}

// A child's first checkpoint records its model's tool-session binding before
// the child's first turn, whether the host prepared it or a model spawned it.
func TestChildCreationCheckpointCarriesToolSessionBinding(t *testing.T) {
	binding := model.ToolSessionBinding{Key: "schema protocol", Value: "v1"}
	for _, tc := range []struct {
		name    string
		spawned bool
	}{{"prepared", false}, {"spawned", true}} {
		t.Run(tc.name, func(t *testing.T) {
			child := &sdk.Agent{Name: "child", Description: "child", Parameters: agentctx.AgentParameters{Model: toolSessionModel{binding: binding, ModelFunc: func(context.Context, model.Request) (model.Response, error) {
				return testkit.Completion("done"), nil
			}}}}
			var rootCalls atomic.Int32
			root := testkit.ModelFunc(func(c context.Context, r model.Request) (model.Response, error) {
				if rootCalls.Add(1) == 1 {
					return testkit.CallsTool("spawn_agent", map[string]string{"name": "child", "instruction": "work"})(c, r)
				}
				return testkit.Completion("ack"), nil
			})
			var mu sync.Mutex
			var first *sdk.AgentCheckpoint
			record := func(agent sdk.AgentCheckpoint) {
				if agent.Name == "child" && first == nil {
					first = &agent
				}
			}
			s := testkit.OpenSession(t, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: root}, Subagents: []*sdk.Agent{child}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Checkpoint: func(c sdk.Checkpoint) error {
				mu.Lock()
				defer mu.Unlock()
				for _, created := range c.CreatedAgents {
					record(created)
				}
				if c.Agent != nil {
					record(*c.Agent)
				}
				return nil
			}})
			if tc.spawned {
				task, err := startTask(s, "delegate")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = task.Wait(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else if _, err := s.PrepareChildren(sdk.SpawnRequest{Name: "child", Instruction: "work"}); err != nil {
				t.Fatal(err)
			}
			if err := s.WaitIdle(t.Context()); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if first == nil || first.ToolSessionBindings[binding.Key] != binding.Value {
				t.Fatalf("first child checkpoint lacks the tool-session binding: %+v", first)
			}
		})
	}
}
