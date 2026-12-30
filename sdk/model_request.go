package sdk

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func (a *Session) composeSystemPrompt(ctx context.Context, run *Task, call int, history []model.Message, definition *preparedDefinition) (string, []model.ToolDefinition, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	promptContext := func() PromptContext {
		return PromptContext{Context: ctx, Agent: a.agentContext(definition), TaskID: run.id,
			Messages: model.NewList(history), ModelCall: call}
	}
	guidance := definition.parameters.SystemPrompt
	if definition.callbacks.SystemPrompt != nil {
		var err error
		guidance, err = definition.callbacks.SystemPrompt(promptContext())
		if err != nil {
			return "", nil, fmt.Errorf("system prompt callback: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	descriptionContext := tool.DescriptionContext{Context: ctx, AllowTool: func(name string) bool { return allowsBridgeTool(definition, name) }}
	if definition.dynamicDescriptions {
		descriptionContext.Agent = a.agentContext(definition)
	}
	definitions, err := a.nativeToolDefinitions(definition, descriptionContext)
	if err != nil {
		return "", nil, err
	}
	prompt := "<system-prompt>\n" + guidance + "\n</system-prompt>"
	if cwd := a.WorkingDir(); cwd != "" {
		prompt += "\n<working-directory>\nWorking directory: " + runtimeText(cwd) + "\n</working-directory>"
	}
	return prompt, definitions, nil
}

func (a *Session) nativeToolDefinitions(d *preparedDefinition, c tool.DescriptionContext) ([]model.ToolDefinition, error) {
	if len(d.deferredNames) == 0 {
		return d.tools.ResolveDefinitions(c)
	}
	loaded := a.deferredExposure(d)
	caps := model.ToolLoadingCapabilitiesOf(d.parameters.Model)
	hosted := model.HostedDeferredSearch(d.parameters.Model)
	local := !hosted
	var visible []tool.Tool
	for _, name := range d.tools.Names() {
		if name == loadToolsName && caps.ClientSearch || (name == loadToolsName || name == searchToolsName) && !local {
			continue
		}
		if !d.deferredNames[name] || loaded[name] || caps.ClientSearch || hosted {
			t, _ := d.tools.Lookup(name)
			visible = append(visible, t)
		}
	}
	registry, err := tool.NewRegistry(visible)
	if err != nil {
		return nil, err
	}
	definitions, err := registry.ResolveDefinitions(c)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	versions := maps.Clone(a.toolExposureVersions)
	a.mu.Unlock()
	for i, definition := range definitions {
		name := definition.Name()
		if d.deferredNames[name] && (caps.ClientSearch || hosted) {
			definitions[i] = definition.WithDeferred(true).WithExposureVersion(versions[name])
		}
		if name == searchToolsName && caps.ClientSearch {
			in := definition.Input()
			in.Description = "Find and load permitted tools by name or capability. An exact tool name loads that tool."
			definitions[i], err = model.NewToolDefinition(in)
			if err != nil {
				return nil, err
			}
		}
	}
	return definitions, nil
}

func projectContextWindow(m model.Model, template model.RequestInput, window ContextWindow) model.Request {
	promotion, ok := m.(model.RuntimeContextPromoter)
	promote := ok && promotion.PromotesRuntimeContext()
	template.Messages = make([]model.Message, 0, window.Len())
	caps := model.ToolLoadingCapabilitiesOf(m)
	hosted := model.HostedDeferredSearch(m)
	identity := model.IdentityOf(m)
	tracksTools := caps.InlineUpdates || hosted || caps.ClientSearch
	var timeline toolTimeline
	var baseline strings.Builder
	for i, entry := range window.All() {
		if tracksTools {
			timeline.add(entry.toolState, identity, len(template.Messages))
			if i > 0 && caps.ClientSearch && entry.Message.Role() == model.Tool {
				unit := ContextUnit{messages: model.NewList(window.messages[i-1 : i+1])}
				for _, exposure := range unit.clientToolExposures() {
					if exposure.matches(identity) {
						timeline.recordExposure(exposure.Definition, len(template.Messages)+1, false)
					}
				}
			}
		}
		suggestion := runtimeKeyInSection(entry.Runtime.Key, runtimeDeferredToolsSection)
		if suggestion && hosted {
			continue
		}
		if entry.Kind == RuntimeBaselineKind && (promote || suggestion) {
			baseline.WriteByte('\n')
			baseline.WriteString(entry.Message.Text())
			continue
		}
		template.Messages = append(template.Messages, entry.Message)
	}
	if baseline.Len() > 0 {
		template.SystemPrompt += "\n<runtime-context-baseline>" + baseline.String() + "\n</runtime-context-baseline>"
	}
	if tracksTools {
		current := append([]model.ToolDefinition{}, template.Tools...)
		before := len(template.Messages)
		timeline.add(timeline.next(current, identity), identity, before)
		template.Tools, template.ToolUpdates = timeline.leading, timeline.updates
		template.ActiveTools = current
		template.ToolReplayStart = timeline.replayStart
		for _, exposure := range window.ToolExposures() {
			if exposure.matches(identity) {
				template.ToolExposures = append(template.ToolExposures, model.ToolExposure{Definition: exposure.Definition, Baseline: true})
			}
		}
		template.ToolExposures = append(template.ToolExposures, timeline.exposures...)
	}
	return model.NewRequest(template)
}
