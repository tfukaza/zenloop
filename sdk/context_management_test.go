package sdk_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestManageContextComposesOnceAndAccountsUsage(t *testing.T) {
	var order []string
	var escaped sdk.ContextManagementContext
	prompts := 0
	s := mustSession(t, sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
			order = append(order, "generate")
			if r.Messages().Len() != 3 || len(r.Input().Messages) != 2 || r.RequestOnlyMessages().Len() != 1 || r.Messages().At(0).Text() != "checkpoint" || r.Messages().At(1).Text() != "question" || !strings.Contains(r.RequestOnlyMessages().At(0).Text(), "notice") {
				return model.Response{}, errors.New("wrong final request")
			}
			out := completion("done")
			out.Usage = model.Usage{InputTokens: 7, OutputTokens: 1, TotalTokens: 8}
			return out, nil
		})},
		Callbacks: sdk.AgentCallbacks{
			PrepareContext: func(c sdk.ModelCallContext) (sdk.ContextPreparation, error) {
				order = append(order, "prepare")
				return sdk.ContextPreparation{SystemNotices: []string{"notice"}}, nil
			},
			SystemPrompt: func(c sdk.PromptContext) (string, error) {
				prompts++
				order = append(order, "prompt")
				return "guidance", nil
			},
			ManageContext: func(c sdk.ContextManagementContext) error {
				escaped = c
				order = append(order, "manage")
				r := c.Request.Request()
				if !strings.Contains(r.SystemPrompt(), "guidance") || c.RequestOnlyMessages.Len() != 1 || c.Window.Len() != 1 {
					return errors.New("incomplete callback snapshot")
				}
				if err := c.RecordUsage(model.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5}); err != nil {
					return err
				}
				w := sdk.NewContextWindow(sdk.ContextWindowInput{Messages: append([]sdk.ContextMessage{{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "checkpoint"})}}, c.Window.Input().Messages...)})
				return c.Editor.Replace(w)
			},
			BeforeModel: []sdk.BeforeModelCallback{func(c sdk.ModelRequestContext) error {
				order = append(order, "before")
				if c.Request.Request().Messages().At(0).Text() != "checkpoint" {
					return errors.New("before saw old request")
				}
				return nil
			}},
		},
	})
	result, err := runSession(s, t.Context(), "question")
	if err != nil {
		t.Fatal(err)
	}
	if prompts != 1 || !reflect.DeepEqual(order, []string{"prepare", "prompt", "manage", "before", "generate"}) {
		t.Fatalf("order=%v prompts=%d", order, prompts)
	}
	if result.Usage.TotalTokens != 13 || result.ModelCalls != 1 {
		t.Fatalf("accounting: %+v", result)
	}
	for _, message := range s.History().All() {
		if strings.Contains(message.Text(), "notice") {
			t.Fatal("request-only notice persisted in history")
		}
	}
	if err := escaped.RecordUsage(model.Usage{TotalTokens: 99}); !errors.Is(err, sdk.ErrEditorExpired) {
		t.Fatalf("escaped recorder: %v", err)
	}
	if err := escaped.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{})); !errors.Is(err, sdk.ErrEditorExpired) {
		t.Fatalf("escaped editor: %v", err)
	}
}

func TestReplaceValidatesAtomicallyAndPreservesIDs(t *testing.T) {
	s, before, _ := contextWithToolExchange(t)
	bad := []sdk.ContextWindow{sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{before.At(2)}}), sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{before.At(0), before.At(0)}}), sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{{ID: "foreign", Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "bad"})}}})}
	for _, w := range bad {
		err := s.EditContext(t.Context(), func(c sdk.ContextEditContext) error { return c.Editor.Replace(w) })
		if err == nil || !reflect.DeepEqual(s.ContextWindow(), before) {
			t.Fatalf("non-atomic rejection: %v", err)
		}
	}
	replacement := sdk.NewContextWindow(sdk.ContextWindowInput{Messages: append([]sdk.ContextMessage{{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "summary"})}}, before.Input().Messages[1:3]...)})
	if err := s.EditContext(t.Context(), func(c sdk.ContextEditContext) error { return c.Editor.Replace(replacement) }); err != nil {
		t.Fatal(err)
	}
	after := s.ContextWindow()
	if after.At(0).ID == "" || !reflect.DeepEqual(after.Input().Messages[1:], before.Input().Messages[1:3]) {
		t.Fatalf("wrong replacement: %+v", after)
	}
	editable := replacement.Input()
	child := editable.Messages[1].Message.ToolCalls().At(0).Input()
	child.Arguments[0] = '!'
	input := editable.Messages[1].Message.Input()
	input.ToolCalls[0] = model.NewToolCall(child)
	editable.Messages[1].Message = model.NewMessage(input)
	if !reflect.DeepEqual(s.ContextWindow(), after) {
		t.Fatal("replacement aliases caller")
	}
}

func TestManageContextSnapshotsAndFailedAuxiliaryAccounting(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "owned snapshots", true: "callback failure"}[fail], func(t *testing.T) {
			generations := 0
			failure := errors.New("policy failed")
			callbacks := 0
			s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				generations++
				if r.RequestOnlyMessages().Len() != 1 || r.Messages().At(0).Text() != "question" || !strings.Contains(r.RequestOnlyMessages().At(0).Text(), "notice") || strings.Contains(r.SystemPrompt(), "tampered") {
					return model.Response{}, errors.New("callback snapshot mutation escaped")
				}
				out := completion("done")
				out.InputTokenCount = &model.TokenCount{Known: true, Tokens: 20}
				out.Usage.OutputTokens = 3
				return out, nil
			})}, Callbacks: sdk.AgentCallbacks{
				PrepareContext: func(sdk.ModelCallContext) (sdk.ContextPreparation, error) {
					return sdk.ContextPreparation{SystemNotices: []string{"notice"}}, nil
				},
				ManageContext: func(c sdk.ContextManagementContext) error {
					callbacks++
					r := c.Request.Request().Input()
					r.SystemPrompt = "tampered"
					r.Messages[0] = model.NewMessage(model.MessageInput{Role: model.User, Text: "tampered"})
					r.RequestOnlyMessages[0] = r.Messages[0]
					window := c.Window.Input()
					window.Messages[0].Message = r.Messages[0]
					c.RequestOnlyMessages = model.NewList(r.Messages[:1])
					if callbacks == 1 && c.Previous != nil {
						return errors.New("unexpected previous observation")
					}
					if callbacks > 1 && (c.Previous == nil || c.Previous.Request.CachedTokenCount().Tokens != 20 || c.Previous.OutputTokens != 3 || c.Previous.Model.ModelID() != c.Agent.Parameters.Model.ModelID() || c.Previous.Request.Request().Messages().At(0).Text() != "question") {
						return errors.New("wrong previous observation")
					}
					if c.Previous != nil {
						old := c.Previous.Request.Request().Input()
						old.Messages[0] = model.NewMessage(model.MessageInput{Role: model.User, Text: "tampered"})
						c.Previous.OutputTokens = -99
					}
					if fail {
						if err := c.RecordUsage(model.Usage{TotalTokens: 17}); err != nil {
							return err
						}
						return failure
					}
					return nil
				},
			}})
			result, err := runSession(s, t.Context(), "question")
			if fail {
				if !errors.Is(err, failure) || generations != 0 || result.Usage.TotalTokens != 17 {
					t.Fatalf("failure accounting: %+v %v calls=%d", result, err, generations)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runSession(s, t.Context(), "followup"); err != nil {
				t.Fatal(err)
			}
			if callbacks != 2 || generations != 2 || s.History().At(0).Text() != "question" {
				t.Fatal("snapshot or lifecycle corruption")
			}
		})
	}
}

func TestManageContextUpdateInstallAndRemove(t *testing.T) {
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("done"), nil })}})
	calls := 0
	hook := sdk.ManageContextCallback(func(sdk.ContextManagementContext) error { calls++; return nil })
	for _, install := range []bool{true, false} {
		selected := hook
		if !install {
			selected = nil
		}
		op, err := s.Update(t.Context(), sdk.AgentUpdate{Callbacks: sdk.AgentCallbacksUpdate{ManageContext: &selected}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = op.Wait(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		task, err := sdk.StartTaskForTest(s, "exercise context hook")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := task.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("hook update not applied: %d", calls)
	}
}
