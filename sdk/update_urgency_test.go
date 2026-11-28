package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestUpdateUrgencyPreservesTheCompleteToolBatch(t *testing.T) {
	for _, urgency := range []messaging.Urgency{messaging.Urgent, messaging.Normal, messaging.Unspecified} {
		t.Run(fmt.Sprint(urgency), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			calls, tools := 0, 0
			m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if calls == 1 {
					return batch(call("first", "old"), call("second", "old")), nil
				}
				if tools != 2 || r.Messages().At(2).ToolResults().Len() != 2 {
					return model.Response{}, errors.New("update interrupted a tool batch")
				}
				changed := urgency != messaging.Normal || calls >= 3
				if strings.Contains(r.SystemPrompt(), "new guidance") != changed || (r.Tools().Len() == 0) != changed {
					return model.Response{}, errors.New("configuration applied at the wrong boundary")
				}
				return completion("done"), nil
			})
			s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, SystemPrompt: "old guidance", MaxConcurrentTools: 1}, Tools: []tool.Tool{
				tooltest.Fixture{Spec: spec("old"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
					if tools == 0 {
						close(entered)
						select {
						case <-release:
						case <-c.Done():
							return nil, c.Err()
						}
					}
					if c.Agent.Parameters.SystemPrompt != "old guidance" {
						return nil, errors.New("in-flight tool configuration changed")
					}
					tools++
					return tool.Text("old result"), nil
				}},
			}})
			task, err := sdk.StartTaskForTest(s, "start")
			if err != nil {
				t.Fatal(err)
			}
			awaitSignal(t, entered, "tool batch")
			prompt := "new guidance"
			empty := []tool.Tool{}
			patch := sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &prompt}, Tools: &empty}
			op, err := s.Submit(ctx, sdk.Operation{Update: &patch, Urgency: urgency})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-op.Done():
				t.Fatal("update applied before the tool batch finished")
			default:
			}
			once.Do(func() { close(release) })
			if _, err := task.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := op.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			want := 3
			if urgency != messaging.Normal {
				want = 2
			}
			if calls != want {
				t.Fatalf("model calls = %d, want %d", calls, want)
			}
		})
	}
}

func TestCatalogRemindersDescribeAppliedUpdatesAndExpire(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	calls := 0
	m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		var notices string
		for _, message := range r.Messages().All() {
			if strings.Contains(message.Text(), "<catalog-update>") {
				notices += message.Text()
			}
		}
		if calls == 1 {
			for _, want := range []string{`<skill action="added">new</skill>`, `<skill action="removed">old</skill>`, `<skill action="updated">new</skill>`, `<subagent action="added">unsafe&lt;&amp;&gt;</subagent>`} {
				if !strings.Contains(notices, want) {
					return model.Response{}, fmt.Errorf("missing application-time diff %s: %s", want, notices)
				}
			}
			if !strings.Contains(r.SystemPrompt(), "skills://") {
				return model.Response{}, errors.New("catalog and reminder disagree")
			}
		} else if notices != "" {
			return model.Response{}, errors.New("catalog reminder survived its request")
		}
		return completion("done"), nil
	})
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Skills: []skill.Definition{{Name: "old", Description: "Old", Instructions: "Read the instructions."}}})
	var handles []*sdk.OperationHandle
	err := s.EditContext(ctx, func(sdk.ContextEditContext) error {
		for _, description := range []string{"Intermediate", "Final <description>"} {
			selected := []skill.Definition{{Name: "new", Description: description, Instructions: "Read the instructions."}}
			children := []*sdk.Agent{{Name: "unsafe<&>", Description: "escaped", Parameters: agentctx.AgentParameters{Model: m}}}
			h, err := s.Submit(ctx, sdk.Operation{Update: &sdk.AgentUpdate{Skills: &selected, Subagents: &children}, Urgency: messaging.Urgent})
			if err != nil {
				return err
			}
			handles = append(handles, h)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		if _, err := h.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	task, err := sdk.StartTaskForTest(s, "follow up")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	for _, message := range s.History().All() {
		if strings.Contains(message.Text(), "<catalog-update>") {
			t.Fatal("request-only reminder entered retained history")
		}
	}
}

func TestUpdatePriorityIsFIFOWithinEachLane(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var prompts []string
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	started := false
	m := modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
		if !started {
			started = true
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return model.Response{}, c.Err()
			}
			return batch(call("initial", "noop")), nil
		}
		for _, prompt := range []string{"urgent-one", "urgent-two", "normal-one", "normal-two"} {
			if strings.Contains(r.SystemPrompt(), "<system-prompt>\n"+prompt+"\n") {
				prompts = append(prompts, prompt)
			}
		}
		if len(prompts) == 1 {
			return batch(call("work", "noop")), nil
		}
		return completion("done"), nil
	})
	s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("noop"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return tool.Text("ok"), nil }}}}, sdk.SessionConfig{QueueLimits: sdk.QueueLimits{BatchSize: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	task, err := sdk.StartTaskForTest(s, "hold while updates queue")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "first model request")
	var handles []*sdk.OperationHandle
	err = func() error {
		for _, queued := range []struct {
			prompt  string
			urgency messaging.Urgency
		}{{"normal-one", messaging.Normal}, {"urgent-one", messaging.Urgent}, {"normal-two", messaging.Normal}, {"urgent-two", messaging.Urgent}} {
			patch := sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{SystemPrompt: &queued.prompt}}
			h, err := s.Submit(ctx, sdk.Operation{Update: &patch, Urgency: queued.urgency})
			if err != nil {
				return err
			}
			handles = append(handles, h)
		}
		return nil
	}()
	if err != nil {
		t.Fatal(err)
	}
	once.Do(func() { close(release) })
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		if _, err := h.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Join(prompts, ",") != "urgent-one,urgent-two,normal-one,normal-two" {
		t.Fatalf("application order=%v", prompts)
	}
}

func TestRejectedCatalogApplicationHasNoSuccessReminder(t *testing.T) {
	m := modelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("rejected-only update caused inference")
		return completion("unexpected"), nil
	})
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("load_skill")}}})
	selected := []skill.Definition{{Name: "new", Description: "New", Instructions: "Read the instructions."}}
	patch := sdk.AgentUpdate{Skills: &selected}
	if _, err := s.Submit(t.Context(), sdk.Operation{Update: &patch, Urgency: messaging.Normal + 1}); err == nil {
		t.Fatal("invalid urgency accepted")
	}
	op, err := s.Submit(t.Context(), sdk.Operation{Update: &patch, Urgency: messaging.Urgent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(t.Context()); err == nil {
		t.Fatal("conflicting skill loader was accepted")
	}
	if err := s.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(s.Definition().Skills) != 0 || s.History().Len() != 0 {
		t.Fatal("failed application changed configuration or emitted a success notice")
	}
}
