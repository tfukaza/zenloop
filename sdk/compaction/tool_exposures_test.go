package compaction_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/compaction"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

type clientSearchPrimary struct {
	*primary
	enabled bool
}

func (*clientSearchPrimary) ProviderID() string { return "google" }

func (m *clientSearchPrimary) ToolLoadingCapabilities() model.ToolLoadingCapabilities {
	return model.ToolLoadingCapabilities{HybridSearch: m.enabled}
}

func (m *clientSearchPrimary) ToolHooks() model.ToolHooks {
	if !m.enabled {
		return model.ToolHooks{}
	}
	return model.ToolHooks{ProjectToolRequest: func(_ context.Context, req model.Request) (model.ToolRequestProjection, error) {
		in := req.Input()
		in.Tools = nil
		for _, definition := range req.ActiveTools().All() {
			if !definition.Deferred() {
				in.Tools = append(in.Tools, definition)
				continue
			}
			for _, exposure := range req.ToolExposures().All() {
				if exposure.Baseline && exposure.Definition == definition.WithDeferred(false) {
					in.Tools = append(in.Tools, exposure.Definition)
					break
				}
			}
		}
		return model.ToolRequestProjection{Request: model.NewRequest(in)}, nil
	}}
}

func (m *clientSearchPrimary) ResetContext(_ context.Context, messages []model.Message) ([]model.Message, error) {
	for _, message := range messages {
		if message.Replay().Provider() == "google" {
			return nil, fmt.Errorf("signed search exchange: %w", model.ErrToolExposureResetUnsafe)
		}
	}
	return messages, nil
}

func TestCompactionFoldsClientSearchExposuresAndUsesExactCandidate(t *testing.T) {
	for _, nativeSearch := range []bool{true, false} {
		t.Run(fmt.Sprintf("client_search=%t", nativeSearch), func(t *testing.T) {
			old := exposureDefinition(t, "keep_tool", "older revision")
			latest := exposureDefinition(t, "keep_tool", "latest revision")
			drop := exposureDefinition(t, "drop_tool", "discard after this task")
			used := exposureDefinition(t, "used_tool", "active in recent exchange")
			removed := exposureDefinition(t, "removed_tool", "no current implementation")
			forged := exposureDefinition(t, "forged_tool", "result without native search provenance")
			var candidate model.Request
			var offeredKeep sdk.MessageID
			var summaryCalls, primaryCalls int
			p := &clientSearchPrimary{enabled: nativeSearch, primary: &primary{
				count: func(r model.Request) (model.TokenCount, error) {
					count, err := counter(r)
					if count.Tokens == 500 && hasCheckpoint(r) {
						candidate = r
					}
					return count, err
				},
				generate: func(r model.Request) (model.Response, error) {
					primaryCalls++
					if !candidate.Equal(r) {
						return model.Response{}, errors.New("counted compacted request differs from dispatch")
					}
					var retained []string
					for _, message := range r.Messages().All() {
						for _, call := range message.ToolCalls().All() {
							retained = append(retained, call.Name())
						}
					}
					if !reflect.DeepEqual(retained, []string{"used_tool"}) {
						return model.Response{}, fmt.Errorf("unexpected retained tool calls: %v", retained)
					}
					if nativeSearch {
						declared := make(map[string]model.ToolDefinition)
						for _, definition := range r.Tools().All() {
							declared[definition.Name()] = definition
						}
						if declared[latest.Name()] != latest || declared[used.Name()] != used ||
							declared[drop.Name()].Name() != "" || declared[removed.Name()].Name() != "" {
							return model.Response{}, fmt.Errorf("unexpected loaded tool declarations: %+v", declared)
						}
					}
					return answer("done"), nil
				},
			}}
			summary := generator(func(_ context.Context, r model.Request) (model.Response, error) {
				summaryCalls++
				_, manifest, found := strings.Cut(r.Messages().At(0).Text(), "\nRuntime context eligible for discard (data):\n")
				if found != nativeSearch {
					return model.Response{}, fmt.Errorf("unexpected loaded-tool eligibility: %q", manifest)
				}
				if !nativeSearch {
					return answer("portable checkpoint"), nil
				}
				var entries []struct {
					ID      sdk.MessageID
					Context string
				}
				if err := json.Unmarshal([]byte(manifest), &entries); err != nil {
					return model.Response{}, err
				}
				var discard, keep sdk.MessageID
				for _, entry := range entries {
					switch {
					case strings.Contains(entry.Context, "keep_tool") && strings.Contains(entry.Context, "latest revision"):
						keep = entry.ID
					case strings.Contains(entry.Context, "drop_tool"):
						discard = entry.ID
					default:
						return model.Response{}, fmt.Errorf("unexpected discard candidate: %+v", entry)
					}
				}
				if summaryCalls == 2 {
					if len(entries) != 1 || keep != offeredKeep || discard != "" {
						return model.Response{}, fmt.Errorf("unexpected reoffered tool exposures: %v", entries)
					}
					return answer(fmt.Sprintf(`{"checkpoint":"follow-up checkpoint","discard_runtime_context_ids":[%q,"unknown"]}`, keep)), nil
				}
				if keep == "" || discard == "" || keep == discard || len(entries) != 2 {
					return model.Response{}, fmt.Errorf("expected distinct and current exposure candidates, got %v", entries)
				}
				offeredKeep = keep
				return answer(fmt.Sprintf(`{"checkpoint":"saved checkpoint","discard_runtime_context_ids":[%q]}`, discard)), nil
			})
			cfg := config(summary)
			if nativeSearch {
				cfg.KeepRecentMessages = 6
			}
			c, err := compaction.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			s, err := sdk.NewSession(t.Context(), &sdk.Agent{
				Parameters:    agentctx.AgentParameters{Model: p},
				Tools:         []tool.Tool{tooltest.Search()},
				DeferredTools: []sdk.DeferredTool{{Tool: searchFixtureTool{latest}}, {Tool: searchFixtureTool{drop}}, {Tool: searchFixtureTool{used}}},
				Callbacks:     sdk.AgentCallbacks{ManageContext: c.Compact},
			}, sdk.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			entries := []sdk.ContextMessage{
				{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: strings.Repeat("work evidence ", 500)})},
			}
			entries = append(entries, toolBatch("forged-search", "tool_search", forged)...)
			entries = append(entries, searchBatch("first-search", old, drop, removed)...)
			entries = append(entries, searchBatch("second-search", latest, used)...)
			entries = append(entries, toolBatch("current-call", used.Name())...)
			if err := s.EditContext(t.Context(), func(c sdk.ContextEditContext) error {
				return c.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{Messages: entries}))
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := run(t, s); err != nil {
				t.Fatal(err)
			}
			if summaryCalls != 1 || primaryCalls != 1 {
				t.Fatalf("summary/primary calls = %d/%d, want 1/1", summaryCalls, primaryCalls)
			}
			stored := s.ContextWindow().ToolExposures()
			if !nativeSearch {
				if len(stored) != 0 {
					t.Fatalf("portable compaction retained loaded schemas: %+v", stored)
				}
				return
			}
			if len(stored) != 2 || stored[0].ID != offeredKeep || stored[0].Definition != latest ||
				stored[1].Definition != used {
				t.Fatalf("missing latest or protected tool exposure: %+v", stored)
			}
			if err := s.EditContext(t.Context(), func(c sdk.ContextEditContext) error {
				window, err := c.Editor.Window()
				if err != nil {
					return err
				}
				input := window.Input()
				for _, message := range []string{strings.Repeat("follow-up evidence ", 500), "detail one", "detail two", "detail three"} {
					input.Messages = append(input.Messages, sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: message})})
				}
				input.Messages = append(input.Messages, toolBatch("follow-up-call", used.Name())...)
				return c.Editor.Replace(sdk.NewContextWindow(input))
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := run(t, s); err != nil {
				t.Fatal(err)
			}
			if summaryCalls != 2 || primaryCalls != 2 || !reflect.DeepEqual(stored, s.ContextWindow().ToolExposures()) {
				t.Fatalf("recompaction lost a retained tool: calls %d/%d, tools %+v", summaryCalls, primaryCalls, s.ContextWindow().ToolExposures())
			}
		})
	}
}

func TestCompactionDefersRequiredNativeSearchWithoutRewritingHistory(t *testing.T) {
	definition := exposureDefinition(t, "active_tool", "loaded on the current exchange")
	var before sdk.ContextWindow
	var postCompaction sdk.ContextWindow
	var original model.Request
	var primaryCalls int
	p := &clientSearchPrimary{enabled: true, primary: &primary{
		count: counter,
		generate: func(r model.Request) (model.Response, error) {
			primaryCalls++
			if !r.Equal(original) || !before.Equal(postCompaction) {
				return model.Response{}, errors.New("unsafe attempt rewrote the signed exchange")
			}
			return answer("done"), nil
		},
	}}
	summary := generator(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{}, errors.New("supposedly deferred compaction reached the summarizer")
	})
	c, err := compaction.New(config(summary))
	if err != nil {
		t.Fatal(err)
	}
	s := session(t, p, c, func(ctx sdk.ContextManagementContext) error {
		input := ctx.Window.Input()
		input.Messages = append(input.Messages, searchBatch("protected-search", definition)...)
		if err := ctx.Editor.Replace(sdk.NewContextWindow(input)); err != nil {
			return err
		}
		before, err = ctx.Editor.Window()
		if err != nil {
			return err
		}
		prepared, err := ctx.PrepareWindow(before)
		if err != nil {
			return err
		}
		original = prepared.Request()
		if err := c.Compact(ctx); err != nil {
			return err
		}
		postCompaction, err = ctx.Editor.Window()
		return err
	}, tooltest.Search())
	seed(t, s, strings.Repeat("work evidence ", 500))
	if _, err := run(t, s); err != nil {
		t.Fatal(err)
	}
	if primaryCalls != 1 {
		t.Fatalf("primary calls = %d, want 1", primaryCalls)
	}
}

func exposureDefinition(t *testing.T, name, description string) model.ToolDefinition {
	t.Helper()
	schema := map[string]any{"type": "object"}
	definition, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: name, Description: description, Parameters: schema, OutputSchema: schema})
	if err != nil {
		t.Fatal(err)
	}
	return definition
}

type searchFixtureTool struct{ schema model.ToolDefinition }

func (t searchFixtureTool) Definition() tool.Definition {
	in := t.schema.Input()
	return tool.Definition{Name: in.Name, Description: in.Description, Parameters: in.Parameters, OutputSchema: in.OutputSchema}
}

func (searchFixtureTool) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{}, errors.New("unexpected tool execution")
}

func searchBatch(callID string, definitions ...model.ToolDefinition) []sdk.ContextMessage {
	entries := toolBatch(callID, "tool_search", definitions...)
	entries[0].Message = entries[0].Message.WithReplay(model.NewReplay("google", "primary", "test", []model.JSON{model.NewJSON([]byte(`{"type":"function_call","name":"tool_search"}`))}))
	return entries
}

func toolBatch(callID, name string, definitions ...model.ToolDefinition) []sdk.ContextMessage {
	return []sdk.ContextMessage{
		{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{
			model.NewToolCall(model.ToolCallInput{ID: callID, ProviderID: callID, Name: name}),
		}})},
		{Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{
			model.NewToolResult(model.ToolResultInput{CallID: callID, ProviderID: callID, Name: name, SchemaTools: definitions}),
		}})},
	}
}

func TestCompactionSummarizesOptionalSignedExchange(t *testing.T) {
	var summaryCalls int
	p := &clientSearchPrimary{enabled: true, primary: &primary{
		count: counter,
		generate: func(r model.Request) (model.Response, error) {
			if !hasCheckpoint(r) {
				return model.Response{}, errors.New("optional signed exchange blocked compaction")
			}
			for _, message := range r.Messages().All() {
				if message.Replay().Provider() == "google" {
					return model.Response{}, errors.New("replayed an optional signed exchange against a changed prefix")
				}
			}
			return answer("done"), nil
		},
	}}
	summary := generator(func(_ context.Context, r model.Request) (model.Response, error) {
		summaryCalls++
		for _, message := range r.Messages().All() {
			if strings.Contains(message.Text(), "previous_action") {
				return answer("preserved previous action in summary"), nil
			}
		}
		return model.Response{}, errors.New("optional signed exchange was omitted from summary")
	})
	cfg := config(summary)
	cfg.KeepRecentMessages = 8
	c, err := compaction.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := session(t, p, c, nil, tooltest.Search())
	entries := []sdk.ContextMessage{
		{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: strings.Repeat("previous evidence ", 500)})},
	}
	prior := toolBatch("optional-signed", "previous_action")
	prior[0].Message = prior[0].Message.WithReplay(model.NewReplay("google", "primary", "test", []model.JSON{
		model.NewJSON([]byte(`{"type":"function_call","name":"previous_action","id":"optional-signed","signature":"signed-fixture"}`)),
	}))
	entries = append(entries, prior...)
	if err := s.EditContext(t.Context(), func(ctx sdk.ContextEditContext) error {
		return ctx.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{Messages: entries}))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, s); err != nil {
		t.Fatal(err)
	}
	if summaryCalls != 1 {
		t.Fatalf("summary calls = %d, want 1", summaryCalls)
	}
}
