package sdk

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/work"
)

func TestPreparedPromptRefreshAndOwnership(t *testing.T) {
	makeTool := func(name string) tool.Tool {
		return tooltest.Fixture{Spec: tool.Definition{Name: name, Description: name + " description", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}}
	}
	d, err := prepareDefinitions(t.Context(), &Agent{Name: "worker<&", Parameters: agentctx.AgentParameters{Model: transcriptModel{}}, Tools: []tool.Tool{makeTool("original")}, Skills: []skill.Definition{{Name: "original", Description: "Old skill", Instructions: "Original instructions"}}}, capability.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	compose := func(d *preparedDefinition) (string, []model.ToolDefinition) {
		t.Helper()
		p, defs, err := s.composeSystemPrompt(t.Context(), &sessionTask{id: "task"}, 1, nil, d)
		if err != nil {
			t.Fatal(err)
		}
		return p, defs
	}
	before, defs := compose(d)
	schema := defs[0].Input()
	schema.Parameters["type"] = "string"
	again, defs := compose(d)
	if again != before || !strings.Contains(defs[0].Parameters().String(), `"type":"object"`) || strings.Contains(again, "worker") {
		t.Fatal("prompt/schema ownership or metadata escaping changed")
	}
	tools := []tool.Tool{makeTool("replacement")}
	skills := []skill.Definition{{Name: "original", Description: "New skill", Instructions: "Replacement instructions"}, {Name: "later", Description: "LATER_SKILL_DESCRIPTION", Instructions: "Later instructions"}}
	next, err := prepareUpdate(t.Context(), d, AgentUpdate{Tools: &tools, Skills: &skills})
	if err != nil {
		t.Fatal(err)
	}
	after, nextDefinitions := compose(next)
	if after != before || nextDefinitions[0].Name() != "replacement" {
		t.Fatal("updated native capabilities changed the stable system prompt")
	}
	unchanged, _ := compose(d)
	if unchanged != before {
		t.Fatal("update mutated baseline prompt")
	}
}

func TestWorkEventPayloadOwnership(t *testing.T) {
	count := int64(3)
	event := diagnosticEvent{Usage: model.Usage{ReasoningTokens: &count}, Delivery: &deliveryEvent{Count: 1}}
	s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}, Callbacks: AgentCallbacks{}}, withTraceConfig(SessionConfig{WorkingDir: t.TempDir()}, traceEvents(t, []func(traceObservation){func(c traceObservation) {
		c.Event.Attributes["agent_id"] = "changed"
		c.Event.Measurements["model.reasoning_tokens"] = 9
		c.Event.Measurements["delivery_count"] = 9
	}})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	s.emitWorkEvent(t.Context(), "task", event)
	if count != 3 || event.Delivery.Count != 1 {
		t.Fatal("event callback mutated source payload")
	}
}

func TestBackgroundNoticeRetainsOnlyRunningWork(t *testing.T) {
	s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	done := make(chan struct{})
	close(done)
	s.backgroundToolRuns = []*ToolRun{&ToolRun{done: done, info: work.Info{ID: "finished", Kind: work.ToolKind, Status: work.Completed}}, &ToolRun{done: make(chan struct{}), info: work.Info{ID: "active", Kind: work.ToolKind, Status: work.Running}}}
	notice := s.backgroundNotice()
	if strings.Contains(notice, "finished") || !strings.Contains(notice, `id="active"`) {
		t.Fatalf("notice=%s", notice)
	}
	if len(s.Background()) != 2 {
		t.Fatal("notice discarded retained work")
	}
}

// BenchmarkPromptComposition isolates steady-state prompt rendering from model I/O.
func BenchmarkPromptComposition(b *testing.B) {
	for _, completed := range []int{0, 1000} {
		for _, dynamic := range []bool{false, true} {
			b.Run(fmt.Sprintf("completed=%d/dynamic=%t", completed, dynamic), func(b *testing.B) {
				var tools []tool.Tool
				for i := 0; i < 8; i++ {
					spec := tool.Definition{Name: fmt.Sprintf("tool_%d", i), Description: "Example tool", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}}}, OutputSchema: tool.TextSchema()}
					if dynamic {
						spec.Callbacks.Describe = func(tool.DescriptionContext) (string, error) { return "Current description", nil }
					}
					tools = append(tools, tooltest.Fixture{Spec: spec})
				}
				s, err := NewSession(b.Context(), &Agent{Name: "worker", Parameters: agentctx.AgentParameters{Model: transcriptModel{}}, Tools: tools}, SessionConfig{WorkingDir: b.TempDir()})
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() { _ = s.Close(context.Background()) })
				a := s
				for range completed {
					a.backgroundToolRuns = append(a.backgroundToolRuns, &ToolRun{info: work.Info{Status: work.Completed}})
				}
				d := a.baselineDefinition()
				run := &sessionTask{id: "task"}
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					if _, _, err := a.composeSystemPrompt(b.Context(), run, 1, nil, d); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
