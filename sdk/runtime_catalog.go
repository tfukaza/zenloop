package sdk

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/internal/prompt"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// ProtectedRuntimeKeys returns a fresh set of catalog keys needed for structured
// results and running work. Context managers should retain these facts.
func (c ContextManagementContext) ProtectedRuntimeKeys() map[string]bool {
	keys := map[string]bool{runtimeResultSubmissionKey: true}
	if c.Agent == nil {
		return keys
	}
	for _, item := range c.Agent.BackgroundWork {
		if item.Status != work.Running {
			continue
		}
		switch item.Kind {
		case work.ToolKind:
			keys[runtimeDeferredToolKey(item.Name)] = true
		case work.AgentKind:
			keys[runtimeAgentInstanceKey(item.AgentID)] = true
			keys[runtimeAgentDefinitionKey(item.Name)] = true
		}
	}
	return keys
}

// RuntimeCatalogFact is the checkpointed, agent-visible value for a catalog key.
type RuntimeCatalogFact struct {
	Key         string `json:"key"`
	Text        string `json:"text"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// RuntimeContextAgent is an addressable agent from the configured directory.
type RuntimeContextAgent struct{ ID, Name string }

// Catalog sections. A key's section is its first path segment, and
// AgentParameters.SystemPromptSections selects sections by these names.
const (
	runtimeIdentitySection      = "identity"
	runtimeAgentsSection        = "agents"
	runtimeChannelsSection      = "channels"
	runtimeSkillsSection        = "skills"
	runtimeMCPSection           = "mcp"
	runtimeDeferredToolsSection = "deferred_tools"
	// runtimeResultSection is not selectable: its contract is always announced.
	runtimeResultSection = "result"
)

const (
	// runtimeResultSubmissionKey is the catalog key of the structured-result contract.
	runtimeResultSubmissionKey = runtimeResultSection + "/submission"

	runtimeIdentityKey         = runtimeIdentitySection + "/self"
	runtimeSkillScriptsKey     = runtimeSkillsSection + "/discovery/" + skill.RunSkillScriptName
	runtimeAgentInstancePrefix = runtimeAgentsSection + "/instance/"
)

// runtimeDeferredToolKey returns the catalog key of a deferred tool name.
func runtimeDeferredToolKey(name string) string { return runtimeDeferredToolsSection + "/" + name }

// runtimeAgentInstanceKey returns the catalog key of an addressable agent.
func runtimeAgentInstanceKey(agentID string) string {
	return runtimeAgentInstancePrefix + agentID
}

// runtimeAgentDefinitionKey returns the catalog key of a declared subagent recipe.
func runtimeAgentDefinitionKey(name string) string {
	return runtimeAgentsSection + "/definition/" + name
}

func runtimeChannelKey(id messaging.QueueID) string {
	return runtimeChannelsSection + "/" + string(id)
}

func runtimeSkillKey(name string) string { return runtimeSkillsSection + "/" + name }

func runtimeMCPKey(server string) string { return runtimeMCPSection + "/" + server }

func runtimeKeySection(key string) string {
	section, _, _ := strings.Cut(key, "/")
	return section
}

func runtimeKeyInSection(key, section string) bool {
	return strings.HasPrefix(key, section+"/")
}

// ValidateSystemPromptSections validates the optional catalog sections.
func ValidateSystemPromptSections(sections []string) error {
	seen := make(map[string]bool, len(sections))
	for _, section := range sections {
		switch section {
		case runtimeIdentitySection, runtimeAgentsSection, runtimeChannelsSection, runtimeSkillsSection, runtimeMCPSection:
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

func runtimeFingerprint(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

const resultContract = "Text is commentary. To finish, call " + resultSubmissionToolDefinitionName + " alone with the final result object. Submission proposes completion; further work or feedback may require a fresh submission."

type runtimeAgentDirectory interface {
	RuntimeContextAgents(*Session) []RuntimeContextAgent
}

type runtimeDirectory struct {
	toolName string
	source   runtimeAgentDirectory
}

func definitionCatalog(d *preparedDefinition) (map[string]RuntimeCatalogFact, []runtimeDirectory, map[string]string) {
	facts := make(map[string]RuntimeCatalogFact)
	var directories []runtimeDirectory
	fingerprints := make(map[string]string)
	add := func(key, text, fingerprint string) {
		facts[key] = RuntimeCatalogFact{Key: key, Text: text, Fingerprint: fingerprint}
	}
	addServer := func(server string) {
		if server != "" {
			add(runtimeMCPKey(server), prompt.Text("MCP server: ", server, ". Use its available tools and resource discovery."), "")
		}
	}
	for _, name := range d.tools.Names() {
		t, _ := d.tools.Lookup(name)
		implementation := tool.Implementation(t)
		if source, ok := implementation.(runtimeAgentDirectory); ok {
			directories = append(directories, runtimeDirectory{name, source})
		}
		if d.mcpToolNames[name] {
			addServer(d.namespaceOf[name].Name)
		} else if remote, ok := implementation.(interface{ Source() string }); ok {
			addServer(remote.Source())
		}
		if directory, ok := implementation.(interface{ RuntimeContextMCPServers() []string }); ok {
			for _, server := range directory.RuntimeContextMCPServers() {
				addServer(server)
			}
		}
		if d.deferredNames[name] {
			spec := t.Definition()
			fingerprints[name] = runtimeFingerprint([]any{spec.Description, spec.Parameters, spec.OutputSchema})
		}
	}
	for _, entry := range d.skills {
		add(runtimeSkillKey(entry.Name), prompt.Text("Skill: ", entry.Name, ". Discover with ", skill.LoadSkillName, " or skills:// where available."), runtimeFingerprint([]string{entry.Description, entry.Instructions, entry.Path}))
	}
	if d.outputSchema != nil {
		add(runtimeResultSubmissionKey, resultContract, runtimeFingerprint(d.outputSchema))
	}
	return facts, directories, fingerprints
}

func (a *Session) definitionFacts(d *preparedDefinition, loaded map[string]bool) map[string]RuntimeCatalogFact {
	facts := maps.Clone(d.contextCatalog)
	add := func(key, text, fingerprint string) {
		facts[key] = RuntimeCatalogFact{Key: key, Text: text, Fingerprint: fingerprint}
	}
	hosted := model.HostedDeferredSearch(d.parameters.Model)
	if !hosted {
		for _, name := range d.tools.Names() {
			if d.suggestedNames[name] && !loaded[name] {
				t, _ := d.tools.Lookup(name)
				line, _, _ := strings.Cut(t.Definition().Description, "\n")
				line = strings.TrimSpace(line)
				if len(line) > 180 {
					end := 180
					for !utf8.RuneStart(line[end]) {
						end--
					}
					line = line[:end]
				}
				text := prompt.Text("Suggested tool: ", name, ".")
				if line != "" {
					text += prompt.Text(" ", line)
				}
				add(runtimeDeferredToolKey(name), text, "")
			}
		}
	}
	add(runtimeIdentityKey, prompt.Text("This agent ID: ", a.id, ". Definition name: ", d.name, "."), "")
	for _, child := range d.subagents {
		add(runtimeAgentDefinitionKey(child.name), prompt.Text("Declared subagent: ", child.name, "."), child.catalogKey+"\x00"+child.description)
	}
	callable := func(name string) bool {
		return d.selected.Tools[name] && (!d.deferredNames[name] || !hosted && loaded[name])
	}
	if callable(skill.RunSkillScriptName) && callable(skill.LoadSkillName) {
		add(runtimeSkillScriptsKey, prompt.Text("Use ", skill.RunSkillScriptName, " for compiled scripts described by ", skill.LoadSkillName, "."), "")
	}
	return facts
}

func (a *Session) runtimeFacts(d *preparedDefinition) map[string]RuntimeCatalogFact {
	a.mu.Lock()
	loaded := a.loadedToolsForLocked(d)
	if len(d.suggestedNames) != 0 && model.ToolLoadingCapabilitiesOf(d.parameters.Model).ClientSearch {
		if loaded == nil {
			loaded = make(map[string]bool)
		}
		identity := model.IdentityOf(d.parameters.Model)
		record := func(exposure ToolExposure) {
			name := exposure.Definition.Name()
			if d.suggestedNames[name] && exposure.matches(identity) &&
				exposure.Definition.ExposureVersion() == a.toolExposureVersions[name] &&
				sameDeferredTool(a.preparedDefinition, d, name) {
				loaded[name] = true
			}
		}
		for entry := a.history.head; entry != nil; entry = entry.next {
			for _, exposure := range entry.value.toolExposures {
				record(exposure)
			}
			if entry.prev == nil || entry.value.Message.Role() != model.Tool {
				continue
			}
			for _, exposure := range clientToolExposures(entry.prev.value, entry.value) {
				record(exposure)
			}
		}
	}
	channels := maps.Clone(a.runtimeChannels)
	a.mu.Unlock()
	facts := a.definitionFacts(d, loaded)
	maps.Copy(facts, channels)
	var agents []RuntimeContextAgent
	directory := false
	for _, entry := range d.contextDirectories {
		if !d.deferredNames[entry.toolName] || loaded[entry.toolName] {
			agents = append(agents, entry.source.RuntimeContextAgents(a)...)
			directory = true
		}
	}
	if !directory {
		for _, agent := range a.Agents() {
			if agent.ID != a.id {
				agents = append(agents, RuntimeContextAgent{ID: agent.ID, Name: agent.Name})
			}
		}
	}
	for _, agent := range agents {
		if agent.ID == "" || agent.ID == a.id {
			continue
		}
		key := runtimeAgentInstanceKey(agent.ID)
		facts[key] = RuntimeCatalogFact{Key: key, Text: prompt.Text("Addressable agent ID: ", agent.ID, ". Name: ", agent.Name, ".")}
	}
	return facts
}

func catalogEntry(fact RuntimeCatalogFact, revision uint64, removed, baseline bool) ContextMessage {
	kind, disposition, text := RuntimeContextKind, "available", fact.Text
	if baseline {
		kind = RuntimeBaselineKind
	}
	if removed {
		disposition, text = "removed", ""
	}
	text = fmt.Sprintf("[Runtime context]\n<resource key=\"%s\" revision=\"%d\" state=\"%s\">%s</resource>", prompt.Text(fact.Key), revision, disposition, text)
	return runtimeEntry(kind, text, RuntimeContextRecord{Key: fact.Key, Revision: revision, Removed: removed})
}

func catalogKind(kind string) bool { return kind == RuntimeContextKind || kind == RuntimeBaselineKind }

func (a *Session) refreshRuntimeContext(ctx context.Context, effective, commit *preparedDefinition) error {
	a.mu.Lock()
	initial := !a.runtimeSeeded
	hasInbox := a.inbox != nil
	needsChannelSnapshot := !a.runtimeChannelsListed
	sections := a.preparedDefinition.parameters.SystemPromptSections
	a.mu.Unlock()
	if needsChannelSnapshot && commit == nil && hasInbox && slices.Contains(effective.parameters.SystemPromptSections, runtimeChannelsSection) {
		if _, err := a.Channels(ctx); err != nil {
			return fmt.Errorf("system prompt channels: %w", err)
		}
	}
	facts := a.runtimeFacts(effective)
	a.mu.Lock()
	defer a.mu.Unlock()
	bindings, newBinding, err := bindToolSession(a.toolSessionBindings, effective.toolBinding)
	if err != nil {
		return err
	}
	if a.runtimeSeeded && commit == nil && !newBinding && maps.Equal(a.runtimeCatalog, facts) {
		return nil
	}
	var entries []ContextMessage
	revision := a.runtimeRevision
	seeded := a.runtimeSeeded || commit == nil
	seeding := initial && commit == nil
	for _, key := range slices.Sorted(maps.Keys(facts)) {
		fact := facts[key]
		before, found := a.runtimeCatalog[key]
		section := runtimeKeySection(key)
		if initial && commit != nil && section == runtimeDeferredToolsSection {
			continue
		}
		selected := slices.Contains(effective.parameters.SystemPromptSections, section)
		seed := seeding && (selected || section == runtimeDeferredToolsSection)
		addedSection := commit != nil && !initial && selected && !slices.Contains(sections, section)
		if seed || addedSection || before != fact || (seeding && key == runtimeResultSubmissionKey) {
			if seeding && !seed && !found && strings.HasPrefix(key, runtimeAgentInstancePrefix) {
				continue
			}
			revision++
			entries = append(entries, catalogEntry(fact, revision, false, seed))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(a.runtimeCatalog)) {
		if initial && commit != nil && runtimeKeyInSection(key, runtimeDeferredToolsSection) {
			continue
		}
		if _, ok := facts[key]; !ok {
			revision++
			entries = append(entries, catalogEntry(a.runtimeCatalog[key], revision, true, false))
		}
	}
	return a.commitRuntimeContextLocked(entries, facts, revision, seeded, commit, bindings)
}

// commitRuntimeContextLocked persists one unit of catalog observation and its records.
func (a *Session) commitRuntimeContextLocked(entries []ContextMessage, facts map[string]RuntimeCatalogFact, revision uint64, seeded bool, next *preparedDefinition, bindings map[string]string) error {
	versions := a.toolExposureVersions
	if next != nil {
		changed := false
		for name := range a.preparedDefinition.deferredNames {
			if a.preparedDefinition.selected.Tools[name] && !sameDeferredTool(a.preparedDefinition, next, name) {
				if !changed {
					versions = maps.Clone(versions)
					if versions == nil {
						versions = make(map[string]uint64)
					}
					changed = true
				}
				versions[name]++
			}
		}
	}
	if a.session.checkpoint != nil {
		metadata := a.agentCheckpointLocked()
		if next != nil {
			metadata = a.boundCheckpointLocked(next)
			metadata.ToolExposureVersions = maps.Clone(versions)
		}
		metadata.RuntimeCatalog = catalogFacts(facts)
		metadata.RuntimeRevision, metadata.RuntimeSeeded = revision, seeded
		metadata.ToolSessionBindings = maps.Clone(bindings)
		record := Checkpoint{Agent: &metadata}
		if len(entries) > 0 {
			record.Context = &ContextCheckpoint{AgentID: a.id}
			for _, entry := range entries {
				record.Context.Messages = append(record.Context.Messages, CheckpointMessage(entry))
			}
		}
		if err := a.session.commitCheckpoint(record); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		a.history.appendEntry(entry)
	}
	a.runtimeCatalog, a.runtimeRevision, a.runtimeSeeded = facts, revision, seeded
	a.toolSessionBindings = bindings
	if next != nil {
		a.session.reserveDefinitionPaths(next)
		a.reconcileDeferredLocked(next)
		a.toolExposureVersions = versions
		a.preparedDefinition = next
	}
	if log := a.transcript; log != nil && len(entries) > 0 {
		a.mu.Unlock()
		for _, entry := range entries {
			if err := log.write(a.record(contextMutation{Kind: "append", Message: &entry})); err != nil {
				if a.session.logger != nil {
					a.session.logger.Error("recording committed catalog update", "agent", a.id, "error", err)
				}
				break
			}
		}
		a.mu.Lock()
	}
	return nil
}

func catalogFacts(facts map[string]RuntimeCatalogFact) []RuntimeCatalogFact {
	var ordered []RuntimeCatalogFact
	for _, key := range slices.Sorted(maps.Keys(facts)) {
		ordered = append(ordered, facts[key])
	}
	return ordered
}

func channelFact(id messaging.QueueID, name string) RuntimeCatalogFact {
	return RuntimeCatalogFact{Key: runtimeChannelKey(id), Text: prompt.Text("Channel ID: ", string(id), ". Name: ", name, ".")}
}

func (a *Session) observeChannel(id messaging.QueueID, name string, removed bool) {
	fact := channelFact(id, name)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.runtimeChannelVersion++
	if removed {
		delete(a.runtimeChannels, fact.Key)
		return
	}
	if a.runtimeChannels == nil {
		a.runtimeChannels = make(map[string]RuntimeCatalogFact)
	}
	a.runtimeChannels[fact.Key] = fact
}
