package yaml

import (
	"testing"

	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
)

func parseAgentOverrides(text string) (agentrecipe.AgentConfigUpdate, error) {
	var out agentrecipe.AgentConfigUpdate
	err := decodeDocument(text, &out)
	return out, err
}

func TestDeferredToolRegistrationCutover(t *testing.T) {
	for _, source := range []string{
		"deferred_tools: [read]\n",
		"hidden_tools: [read]\n",
	} {
		if _, err := parseAgentOverrides(source); err == nil {
			t.Fatalf("obsolete deferred registration accepted: %s", source)
		}
	}
}
