package sdk

import (
	"context"
	"fmt"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// BenchmarkPromptComposition isolates steady-state prompt rendering from model I/O.
func BenchmarkPromptComposition(b *testing.B) {
	for _, completed := range []int{0, 1000} {
		for _, dynamic := range []bool{false, true} {
			b.Run(fmt.Sprintf("completed=%d/dynamic=%t", completed, dynamic), func(b *testing.B) {
				var tools []tool.Tool
				for i := 0; i < 8; i++ {
					spec := tool.Definition{Name: fmt.Sprintf("tool_%d", i), Description: "Example tool", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}}}, OutputSchema: tool.TextSchema()}
					if dynamic {
						spec.DescriptionCallback = func(tool.DescriptionContext) (string, error) { return "Current description", nil }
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
					a.invoked = append(a.invoked, &ToolRun{info: work.Info{Status: work.Completed}})
				}
				d := a.configuration()
				run := &Task{id: "task"}
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					if _, _, err := a.composeSystemPrompt(b.Context(), run, 1, nil, d, nil); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
