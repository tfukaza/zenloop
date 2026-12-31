// Package runtime maintains the model-visible runtime catalog.
package runtime

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/skill"
)

// Catalog sections. A key's section is its first path segment, and
// AgentParameters.SystemPromptSections selects sections by these names.
const (
	IdentitySection      = "identity"
	AgentsSection        = "agents"
	ChannelsSection      = "channels"
	SkillsSection        = "skills"
	MCPSection           = "mcp"
	DeferredToolsSection = "deferred_tools"
	// resultSection is not selectable: its contract is always announced.
	resultSection = "result"
)

const (
	// ResultSubmissionKey is the catalog key of the structured-result contract.
	ResultSubmissionKey = resultSection + "/submission"

	IdentityKey         = IdentitySection + "/self"
	SkillScriptsKey     = SkillsSection + "/discovery/" + skill.RunSkillScriptName
	agentInstancePrefix = AgentsSection + "/instance/"
)

// DeferredToolKey returns the catalog key of a deferred tool name.
func DeferredToolKey(name string) string { return DeferredToolsSection + "/" + name }

// AgentInstanceKey returns the catalog key of an addressable agent.
func AgentInstanceKey(agentID string) string {
	return agentInstancePrefix + agentID
}

// AgentDefinitionKey returns the catalog key of a declared subagent recipe.
func AgentDefinitionKey(name string) string {
	return AgentsSection + "/definition/" + name
}

func ChannelKey(id messaging.QueueID) string {
	return ChannelsSection + "/" + string(id)
}

func SkillKey(name string) string { return SkillsSection + "/" + name }

func MCPKey(server string) string { return MCPSection + "/" + server }

func Section(key string) string {
	section, _, _ := strings.Cut(key, "/")
	return section
}

func InSection(key, section string) bool {
	return strings.HasPrefix(key, section+"/")
}

// ValidateSections validates the optional catalog sections.
func ValidateSections(sections []string) error {
	seen := make(map[string]bool, len(sections))
	for _, section := range sections {
		switch section {
		case IdentitySection, AgentsSection, ChannelsSection, SkillsSection, MCPSection:
		default:
			return fmt.Errorf("unknown system prompt section %q", section)
		}
		if seen[section] {
			return fmt.Errorf("duplicate system prompt section %q", section)
		}
		seen[section] = true
	}
	return nil
}

func Fingerprint(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
