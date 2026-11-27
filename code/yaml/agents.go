package yaml

import (
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/code"
)

type fileAgent struct {
	path     string
	settings code.AgentConfig
}

func parseYAMLAgent(text string) (code.AgentConfigUpdate, error) {
	var document struct {
		Version                int    `yaml:"version"`
		Kind                   string `yaml:"kind"`
		code.AgentConfigUpdate `yaml:",inline"`
	}
	if err := parseConfig(text, &document); err != nil {
		return code.AgentConfigUpdate{}, err
	}
	if document.Version != 1 || document.Kind != "Agent" {
		return code.AgentConfigUpdate{}, fmt.Errorf("agent definition requires version: 1 and kind: Agent")
	}
	if document.Name == nil || strings.TrimSpace(*document.Name) == "" {
		return code.AgentConfigUpdate{}, fmt.Errorf("agent definition requires a name")
	}
	return document.AgentConfigUpdate, nil
}

// parseAgentFile accepts YAML frontmatter and a Markdown prompt body. An absent
// or whitespace-only body leaves SystemPrompt omitted for baseline inheritance.
func parseAgentFile(text string) (code.AgentConfigUpdate, error) {
	first, rest, hasNewline := strings.Cut(text, "\n")
	if strings.TrimSuffix(first, "\r") != "---" {
		return code.AgentConfigUpdate{}, fmt.Errorf("agent file must start with YAML frontmatter")
	}
	if !hasNewline {
		return code.AgentConfigUpdate{}, fmt.Errorf("unclosed YAML frontmatter")
	}
	var front strings.Builder
	for {
		line, next, hasNewline := strings.Cut(rest, "\n")
		if strings.TrimSuffix(line, "\r") == "---" {
			out, err := parseAgentOverrides(front.String())
			if err != nil {
				return code.AgentConfigUpdate{}, err
			}
			if out.SystemPrompt != nil {
				return code.AgentConfigUpdate{}, fmt.Errorf("agent frontmatter cannot contain system_prompt; use the Markdown body")
			}
			if out.Name == nil || strings.TrimSpace(*out.Name) == "" {
				return code.AgentConfigUpdate{}, fmt.Errorf("agent frontmatter requires a nonblank name")
			}
			if out.Description == nil || strings.TrimSpace(*out.Description) == "" {
				return code.AgentConfigUpdate{}, fmt.Errorf("agent frontmatter requires a nonblank description")
			}
			if strings.TrimSpace(next) != "" {
				out.SystemPrompt = &next
			}
			return out, nil
		}
		front.WriteString(line)
		if hasNewline {
			front.WriteByte('\n')
		}
		if front.Len() > maxFrontmatterBytes {
			return code.AgentConfigUpdate{}, fmt.Errorf("frontmatter exceeds %d bytes", maxFrontmatterBytes)
		}
		if !hasNewline {
			return code.AgentConfigUpdate{}, fmt.Errorf("unclosed YAML frontmatter")
		}
		rest = next
	}
}
