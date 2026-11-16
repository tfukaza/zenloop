package yaml

import (
	"fmt"
	"io"
	"strings"

	"github.com/tfukaza/zenloop/code"
	yamlv3 "go.yaml.in/yaml/v3"
)

func parseAgentOverrides(text string) (code.AgentConfigUpdate, error) {
	var out code.AgentConfigUpdate
	err := parseConfig(text, &out)
	return out, err
}

func parseConfig(text string, out any) error {
	var document yamlv3.Node
	decoder := yamlv3.NewDecoder(strings.NewReader(text))
	if err := decoder.Decode(&document); err != nil {
		return fmt.Errorf("agent config: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yamlv3.MappingNode {
		return fmt.Errorf("agent config must be a YAML mapping")
	}
	if err := validateYAML(&document, map[*yamlv3.Node]bool{}); err != nil {
		return err
	}
	var extra yamlv3.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		if err != nil {
			return fmt.Errorf("agent config: %w", err)
		}
		return fmt.Errorf("agent config must contain one YAML document")
	}
	decoder = yamlv3.NewDecoder(strings.NewReader(text))
	decoder.KnownFields(true)
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("agent config: %w", err)
	}
	return nil
}

// validateYAML visits each node once; true marks an active path and false a
// validated subtree. Shared aliases must not expand the validation work.
func validateYAML(node *yamlv3.Node, visited map[*yamlv3.Node]bool) error {
	if active, seen := visited[node]; seen {
		if active {
			return fmt.Errorf("agent config contains a cyclic YAML alias")
		}
		return nil
	}
	visited[node] = true
	if node.Tag == "!!null" {
		return fmt.Errorf("agent config null values are not supported (line %d)", node.Line)
	}
	if node.Kind == yamlv3.AliasNode {
		if err := validateYAML(node.Alias, visited); err != nil {
			return err
		}
	}
	if node.Kind == yamlv3.MappingNode {
		keys := make(map[string]bool, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind != yamlv3.ScalarNode || key.Tag != "!!str" {
				return fmt.Errorf("agent config keys must be strings (line %d)", key.Line)
			}
			if keys[key.Value] {
				return fmt.Errorf("duplicate agent config key %q (line %d)", key.Value, key.Line)
			}
			keys[key.Value] = true
		}
	}
	for _, child := range node.Content {
		if err := validateYAML(child, visited); err != nil {
			return err
		}
	}
	visited[node] = false
	return nil
}
