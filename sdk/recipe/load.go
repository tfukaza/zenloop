package recipe

import (
	"fmt"
	"github.com/tfukaza/zenloop/sdk/configfile"
	"io"
	"strings"
)

const maxFrontmatterBytes = 64 << 10

const maxRecipeBytes = 1 << 20

func read(source io.Reader) (string, error) {
	if source == nil {
		return "", fmt.Errorf("agent recipe source is required")
	}
	b, err := io.ReadAll(io.LimitReader(source, maxRecipeBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxRecipeBytes {
		return "", fmt.Errorf("agent recipe exceeds %d bytes", maxRecipeBytes)
	}
	return string(b), nil
}

func decode(text string, dest any) error {
	if _, err := configfile.Mapping(text, false); err != nil {
		return err
	}
	return configfile.DecodeKnown(text, dest)
}

func parseOverrides(text string) (AgentConfigUpdate, error) {
	var out AgentConfigUpdate
	err := decode(text, &out)
	return out, err
}

// LoadYAML decodes a versioned agent recipe without resolving named bindings.
func LoadYAML(source io.Reader) (AgentConfigUpdate, error) {
	text, err := read(source)
	if err != nil {
		return AgentConfigUpdate{}, err
	}
	var document struct {
		Version           int    `yaml:"version"`
		Kind              string `yaml:"kind"`
		AgentConfigUpdate `yaml:",inline"`
	}
	if err := decode(text, &document); err != nil {
		return AgentConfigUpdate{}, err
	}
	if document.Version != 1 || document.Kind != "Agent" {
		return AgentConfigUpdate{}, fmt.Errorf("agent definition requires version: 1 and kind: Agent")
	}
	if document.Name == nil || strings.TrimSpace(*document.Name) == "" {
		return AgentConfigUpdate{}, fmt.Errorf("agent definition requires a name")
	}
	return document.AgentConfigUpdate, nil
}

// LoadMarkdown accepts YAML frontmatter and a Markdown prompt body. An absent
// or whitespace-only body leaves SystemPrompt omitted for baseline inheritance.
func LoadMarkdown(source io.Reader) (AgentConfigUpdate, error) {
	text, err := read(source)
	if err != nil {
		return AgentConfigUpdate{}, err
	}
	first, rest, hasNewline := strings.Cut(text, "\n")
	if strings.TrimSuffix(first, "\r") != "---" {
		return AgentConfigUpdate{}, fmt.Errorf("agent file must start with YAML frontmatter")
	}
	if !hasNewline {
		return AgentConfigUpdate{}, fmt.Errorf("unclosed YAML frontmatter")
	}
	var front strings.Builder
	for {
		line, next, hasNewline := strings.Cut(rest, "\n")
		if strings.TrimSuffix(line, "\r") == "---" {
			out, err := parseOverrides(front.String())
			if err != nil {
				return AgentConfigUpdate{}, err
			}
			if out.SystemPrompt != nil {
				return AgentConfigUpdate{}, fmt.Errorf("agent frontmatter cannot contain system_prompt; use the Markdown body")
			}
			if out.Name == nil || strings.TrimSpace(*out.Name) == "" {
				return AgentConfigUpdate{}, fmt.Errorf("agent frontmatter requires a nonblank name")
			}
			if out.Description == nil || strings.TrimSpace(*out.Description) == "" {
				return AgentConfigUpdate{}, fmt.Errorf("agent frontmatter requires a nonblank description")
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
			return AgentConfigUpdate{}, fmt.Errorf("frontmatter exceeds %d bytes", maxFrontmatterBytes)
		}
		if !hasNewline {
			return AgentConfigUpdate{}, fmt.Errorf("unclosed YAML frontmatter")
		}
		rest = next
	}
}
