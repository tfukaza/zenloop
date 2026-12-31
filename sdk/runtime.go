package sdk

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/internal/identity"
	"github.com/tfukaza/zenloop/sdk/internal/prompt"
	"github.com/tfukaza/zenloop/sdk/internal/providerbinding"
	"github.com/tfukaza/zenloop/sdk/internal/runtime"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// agentContext tracks model-visible capability changes and live notices.
type agentContext struct {
	catalog        map[string]RuntimeCatalogFact
	channels       map[string]RuntimeCatalogFact
	channelVersion uint64
	channelsListed bool
	revision       uint64
	seeded         bool
	liveNotices    []*SystemNotice
}

// ProtectedRuntimeKeys returns a fresh set of catalog keys needed for structured
// results and running work. Context managers should retain these facts.
func (c ContextManagementContext) ProtectedRuntimeKeys() map[string]bool {
	keys := map[string]bool{runtime.ResultSubmissionKey: true}
	if c.Agent == nil {
		return keys
	}
	for _, item := range c.Agent.BackgroundWork {
		if item.Status != work.Running && AgentState(item.State) != AgentRunning {
			continue
		}
		switch item.Kind {
		case work.ToolKind:
			keys[runtime.DeferredToolKey(item.Name)] = true
		case work.AgentKind:
			keys[runtime.AgentInstanceKey(item.AgentID)] = true
			keys[runtime.AgentDefinitionKey(item.Name)] = true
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

// ValidateSystemPromptSections validates the optional catalog sections.
func ValidateSystemPromptSections(sections []string) error {
	return runtime.ValidateSections(sections)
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
			add(runtime.MCPKey(server), prompt.Text("MCP server: ", server, ". Use its available tools and resource discovery."), "")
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
			fingerprints[name] = runtime.Fingerprint([]any{spec.Description, spec.Parameters, spec.OutputSchema})
		}
	}
	for _, entry := range d.skills {
		add(runtime.SkillKey(entry.Name), prompt.Text("Skill: ", entry.Name, ". Discover with ", skill.LoadSkillName, " or skills:// where available."), runtime.Fingerprint([]string{entry.Description, entry.Instructions, entry.Path}))
	}
	if d.outputSchema != nil {
		add(runtime.ResultSubmissionKey, resultContract, runtime.Fingerprint(d.outputSchema))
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
				add(runtime.DeferredToolKey(name), text, "")
			}
		}
	}
	add(runtime.IdentityKey, prompt.Text("This agent ID: ", a.id, ". Definition name: ", d.name, "."), "")
	for _, child := range d.subagents {
		add(runtime.AgentDefinitionKey(child.name), prompt.Text("Declared subagent: ", child.name, "."), child.catalogKey+"\x00"+child.description)
	}
	callable := func(name string) bool {
		return d.selected.Tools[name] && (!d.deferredNames[name] || !hosted && loaded[name])
	}
	if callable(skill.RunSkillScriptName) && callable(skill.LoadSkillName) {
		add(runtime.SkillScriptsKey, prompt.Text("Use ", skill.RunSkillScriptName, " for compiled scripts described by ", skill.LoadSkillName, "."), "")
	}
	return facts
}

func (a *Session) runtimeFacts(d *preparedDefinition) map[string]RuntimeCatalogFact {
	a.mu.Lock()
	loaded := a.loadedToolsForLocked(d)
	if len(d.suggestedNames) != 0 && model.ToolLoadingCapabilitiesOf(d.parameters.Model).HybridSearch {
		if loaded == nil {
			loaded = make(map[string]bool)
		}
		identity := model.IdentityOf(d.parameters.Model)
		record := func(exposure ToolExposure) {
			name := exposure.Definition.Name()
			if d.suggestedNames[name] && exposure.matches(identity) &&
				exposure.Definition.ExposureVersion() == a.configuration.toolExposureVersions[name] &&
				sameDeferredTool(a.configuration.baseline, d, name) {
				loaded[name] = true
			}
		}
		for entry := a.conversation.history.head; entry != nil; entry = entry.next {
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
	channels := maps.Clone(a.agentContext.channels)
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
		key := runtime.AgentInstanceKey(agent.ID)
		facts[key] = RuntimeCatalogFact{Key: key, Text: prompt.Text("Addressable agent ID: ", agent.ID, ". Name: ", agent.Name, ".")}
	}
	return facts
}

func catalogEntry(fact RuntimeCatalogFact, revision uint64, removed, baseline bool) ContextMessage {
	kind := RuntimeContextKind
	if baseline {
		kind = RuntimeBaselineKind
	}
	text := runtime.RenderFact(fact.Key, fact.Text, revision, removed)
	return runtimeEntry(kind, text, RuntimeContextRecord{Key: fact.Key, Revision: revision, Removed: removed})
}

func catalogKind(kind string) bool { return kind == RuntimeContextKind || kind == RuntimeBaselineKind }

func (a *Session) refreshRuntimeContext(ctx context.Context, effective, commit *preparedDefinition) error {
	a.mu.Lock()
	initial := !a.agentContext.seeded
	hasInbox := a.workQueue.inbox != nil
	needsChannelSnapshot := !a.agentContext.channelsListed
	sections := a.configuration.baseline.parameters.SystemPromptSections
	a.mu.Unlock()
	if needsChannelSnapshot && commit == nil && hasInbox && slices.Contains(effective.parameters.SystemPromptSections, runtime.ChannelsSection) {
		if _, err := a.Channels(ctx); err != nil {
			return fmt.Errorf("system prompt channels: %w", err)
		}
	}
	facts := a.runtimeFacts(effective)
	a.mu.Lock()
	defer a.mu.Unlock()
	bindings, newBinding, err := providerbinding.BindToolSession(a.configuration.toolSessionBindings, effective.toolBinding)
	if err != nil {
		return err
	}
	if a.agentContext.seeded && commit == nil && !newBinding && maps.Equal(a.agentContext.catalog, facts) {
		return nil
	}
	changes, revision := runtime.Diff(a.agentContext.catalog, facts, runtime.CatalogDiff{
		Revision:         a.agentContext.revision,
		Initial:          initial,
		Update:           commit != nil,
		PreviousSections: sections,
		Sections:         effective.parameters.SystemPromptSections,
	})
	var entries []ContextMessage
	if len(changes) != 0 {
		entries = make([]ContextMessage, 0, len(changes))
		for _, change := range changes {
			entries = append(entries, catalogEntry(change.Fact, change.Revision, change.Removed, change.Baseline))
		}
	}
	seeded := a.agentContext.seeded || commit == nil
	return a.commitRuntimeContextLocked(entries, facts, revision, seeded, commit, bindings)
}

// commitRuntimeContextLocked persists one unit of catalog observation and its records.
func (a *Session) commitRuntimeContextLocked(entries []ContextMessage, facts map[string]RuntimeCatalogFact, revision uint64, seeded bool, next *preparedDefinition, bindings map[string]string) error {
	versions := a.configuration.toolExposureVersions
	if next != nil {
		changed := false
		for name := range a.configuration.baseline.deferredNames {
			if a.configuration.baseline.selected.Tools[name] && !sameDeferredTool(a.configuration.baseline, next, name) {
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
	if a.runtime.checkpoint != nil {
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
		if err := a.runtime.commitCheckpoint(record); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		a.conversation.history.appendEntry(entry)
	}
	a.agentContext.catalog, a.agentContext.revision, a.agentContext.seeded = facts, revision, seeded
	a.configuration.toolSessionBindings = bindings
	if next != nil {
		a.runtime.reserveDefinitionPaths(next)
		a.reconcileDeferredLocked(next)
		a.configuration.toolExposureVersions = versions
		a.configuration.baseline = next
	}
	if log := a.conversation.transcript; log != nil && len(entries) > 0 {
		a.mu.Unlock()
		for _, entry := range entries {
			if err := log.Write(a.record(contextMutation{Kind: "append", Message: &entry})); err != nil {
				if a.runtime.logger != nil {
					a.runtime.logger.Error("recording committed catalog update", "agent", a.id, "error", err)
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
	return RuntimeCatalogFact{Key: runtime.ChannelKey(id), Text: prompt.Text("Channel ID: ", string(id), ". Name: ", name, ".")}
}

func (a *Session) observeChannel(id messaging.QueueID, name string, removed bool) {
	fact := channelFact(id, name)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.agentContext.channelVersion++
	if removed {
		delete(a.agentContext.channels, fact.Key)
		return
	}
	if a.agentContext.channels == nil {
		a.agentContext.channels = make(map[string]RuntimeCatalogFact)
	}
	a.agentContext.channels[fact.Key] = fact
}

const (
	// RuntimeContextKind stores a catalog revision in conversation order.
	RuntimeContextKind = "zenloop.runtime"
	// RuntimeBaselineKind stores a catalog revision selected for the next context epoch.
	RuntimeBaselineKind = "zenloop.runtime-baseline"
	// RuntimeEventKind stores a configuration outcome or task lifecycle event.
	RuntimeEventKind = "zenloop.runtime-event"
	// RuntimeContinuationKind stores an instruction scoped to one task response.
	RuntimeContinuationKind = "zenloop.runtime-continuation"
)

// RuntimeContextRecord describes a retained catalog revision or task continuation.
type RuntimeContextRecord struct {
	Key       string `json:"key,omitempty"`
	Revision  uint64 `json:"revision,omitempty"`
	Removed   bool   `json:"removed,omitempty"`
	runID     string
	ModelCall int `json:"model_call,omitempty"`
}

// RunScoped reports whether a runtime record belongs to a single execution.
func (r RuntimeContextRecord) RunScoped() bool { return r.runID != "" }

func runtimeEntry(kind, text string, record RuntimeContextRecord) ContextMessage {
	return ContextMessage{ID: MessageID(identity.Opaque()), Kind: kind, Runtime: record,
		Message: model.NewMessage(model.MessageInput{Role: model.Developer, Text: text})}
}

func hasRuntimeEntry(entry ContextMessage) bool {
	switch entry.Kind {
	case RuntimeContextKind, RuntimeBaselineKind, RuntimeEventKind, RuntimeContinuationKind:
		return true
	default:
		return false
	}
}

func (a *Session) appendRuntimeEvent(text string, scope RuntimeContextRecord) error {
	return a.commitTransition(runtimeEntry(RuntimeEventKind, "[Runtime event]\n"+text, scope), nil)
}

func (a *Session) closeInterruptedContinuations(taskID string) error {
	a.mu.Lock()
	var interrupted []MessageID
	closed := make(map[string]bool)
	for n := a.conversation.history.tail; n != nil && n.value.Message.Role() != model.Assistant; n = n.prev {
		entry := n.value
		if entry.Kind == RuntimeEventKind && entry.Runtime.Key != "" {
			closed[entry.Runtime.Key] = true
		}
		if entry.Kind == RuntimeContinuationKind && entry.Runtime.runID != taskID && !closed[string(entry.ID)] {
			interrupted = append(interrupted, entry.ID)
		}
	}
	a.mu.Unlock()
	for _, id := range interrupted {
		if err := a.appendRuntimeEvent("The preceding run was interrupted. Its continuation instruction has expired. Continue the current assignment.", RuntimeContextRecord{Key: string(id)}); err != nil {
			return err
		}
	}
	return nil
}

func (a *Session) appendRuntimeContinuation(taskID string, call int, text string) error {
	if text == "" {
		text = "Continue the current run."
	}
	text = "[Runtime event]\nFor the next response of the run immediately preceding this record only: " + text
	return a.commitTransition(runtimeEntry(RuntimeContinuationKind, text, RuntimeContextRecord{runID: taskID, ModelCall: call}), nil)
}

// SystemNoticeSpec describes live state to include with subsequent model requests.
// CurrentRun limits the notice to the session run active at registration.
type SystemNoticeSpec struct {
	Key, Text  string
	CurrentRun bool
}

// SystemNotice owns one live registration. Set and Close may run concurrently.
type SystemNotice struct {
	agent *Session
	spec  SystemNoticeSpec // guarded by agent.mu
}

// RegisterSystemNotice registers a live snapshot scoped to this agent or its active task.
func (a *Session) RegisterSystemNotice(spec SystemNoticeSpec) (*SystemNotice, error) {
	if strings.TrimSpace(spec.Key) == "" {
		return nil, fmt.Errorf("system notice key is required")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.lifecycleErrorLocked(sessionFirst); err != nil {
		return nil, err
	}
	if spec.CurrentRun && a.activeTaskLocked() == nil {
		return nil, ErrNotStarted
	}
	for _, n := range a.agentContext.liveNotices {
		if n.spec.Key == spec.Key {
			return nil, fmt.Errorf("system notice key %q is already registered", spec.Key)
		}
	}
	n := &SystemNotice{agent: a, spec: spec}
	a.agentContext.liveNotices = append(a.agentContext.liveNotices, n)
	return n, nil
}

// Set replaces the current text. An empty string temporarily suppresses the notice.
func (n *SystemNotice) Set(text string) error {
	a := n.agent
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.lifecycleErrorLocked(sessionFirst); err != nil {
		return err
	}
	if !slices.Contains(a.agentContext.liveNotices, n) {
		return fmt.Errorf("system notice is no longer registered")
	}
	n.spec.Text = text
	return nil
}

// Close withdraws this registration. It is safe to call more than once.
func (n *SystemNotice) Close() {
	a := n.agent
	a.mu.Lock()
	defer a.mu.Unlock()
	if i := slices.Index(a.agentContext.liveNotices, n); i >= 0 {
		a.agentContext.liveNotices = slices.Delete(a.agentContext.liveNotices, i, i+1)
	}
}

func (a *Session) systemNotices(computed []string) []model.Message {
	var messages []model.Message
	add := func(text string) {
		if text != "" {
			messages = append(messages, model.NewMessage(model.MessageInput{Role: model.Developer, Text: "[System notice]\n" + text}))
		}
	}
	for _, text := range computed {
		add(text)
	}
	add(a.backgroundNotice())
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, n := range a.agentContext.liveNotices {
		add(n.spec.Text)
	}
	return messages
}
