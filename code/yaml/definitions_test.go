package yaml_test

import (
	"strings"
	"testing"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"
)

func TestListDefinitionsResolvesNamedAndFileReferences(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/agents/reviewer.md", "---\nname: reviewer\ndescription: Review work\n---\nReview it.")
	writeHarnessFile(t, dir, ".zenloop/team/review.yaml", `
version: 1
kind: Team
name: review
lead: lead
roles:
  - name: lead
    agent: ../agents/reviewer.md
    instruction: Summarize the review
  - name: peer
    agent: agent:reviewer
    instruction: Review the change
`)
	writeHarnessFile(t, dir, ".zenloop/workflows/quality.yaml", `
version: 1
kind: Workflow
name: quality
steps:
  - name: pass
    repeat:
      limit: 3
      until: {value: steps.review.approved, equals: true}
      steps:
        - name: review
          invoke: {definition: "team:review"}
`)
	items, err := codeyaml.ListDefinitions(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || items[0].Kind != "Agent" || items[0].Name != "reviewer" ||
		items[1].Kind != "Team" || items[1].Name != "review" || items[2].Kind != "Workflow" || items[2].Name != "quality" {
		t.Fatalf("unexpected definitions: %+v", items)
	}
}

func TestListDefinitionsRejectsInvalidGraph(t *testing.T) {
	for _, tc := range []struct{ name, steps, want string }{
		{"cycle", "  - name: again\n    invoke: {definition: './flow.yaml'}\n", "definition cycle"},
		{"missing", "  - name: next\n    invoke: {definition: 'agent:missing'}\n", "unknown definition"},
		{"ambiguous", "  - name: both\n    parallel: []\n    sequence: []\n", "exactly one"},
		{"unknown field", "  - name: wrong\n    unknown: true\n", "field unknown"},
		{"unbounded loop", "  - name: forever\n    repeat: {limit: 0}\n", "positive limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/workflows/flow.yaml", "version: 1\nkind: Workflow\nname: build\nsteps:\n"+tc.steps)
			_, err := codeyaml.ListDefinitions(t.Context(), dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted %q, got %v", tc.want, err)
			}
		})
	}
}
