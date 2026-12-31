package sdk

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/internal/request"

	"github.com/tfukaza/zenloop/sdk/internal/runtime"

	"github.com/tfukaza/zenloop/sdk/internal/prompt"
	"github.com/tfukaza/zenloop/sdk/internal/toolreplay"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func (a *Session) composeSystemPrompt(ctx context.Context, run *sessionTask, call int, history []model.Message, definition *preparedDefinition) (string, []model.ToolDefinition, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	promptContext := func() PromptContext {
		return PromptContext{Context: ctx, Agent: a.agentMetadataSnapshot(definition),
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
		descriptionContext.Agent = a.agentMetadataSnapshot(definition)
	}
	definitions, err := a.nativeToolDefinitions(definition, descriptionContext)
	if err != nil {
		return "", nil, err
	}
	return prompt.System(guidance, a.WorkingDir()), definitions, nil
}

func (a *Session) nativeToolDefinitions(d *preparedDefinition, c tool.DescriptionContext) ([]model.ToolDefinition, error) {
	if len(d.deferredNames) == 0 && !d.selected.Tools[model.ToolSearchName] {
		return d.tools.ResolveDefinitions(c)
	}
	definitions, err := request.ToolDefinitions(c, d.parameters.Model, d.tools, d.deferredNames, a.deferredExposure(d), func() map[string]uint64 {
		a.mu.Lock()
		defer a.mu.Unlock()
		return maps.Clone(a.configuration.toolExposureVersions)
	})
	if err != nil {
		return nil, err
	}
	if d.selected.Tools[model.ToolSearchName] && !slices.ContainsFunc(definitions, func(t model.ToolDefinition) bool { return t.Name() == model.ToolSearchName }) {
		return nil, fmt.Errorf("tool_search must be visible to the model")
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
	tracksTools := caps.InlineUpdates || hosted || caps.HybridSearch
	var timeline toolreplay.Timeline
	var baseline strings.Builder
	for i, entry := range window.All() {
		if tracksTools {
			timeline.Add(entry.toolState, identity, len(template.Messages))
			if i > 0 && caps.HybridSearch && entry.Message.Role() == model.Tool {
				unit := ContextUnit{messages: model.NewList(window.messages[i-1 : i+1])}
				for _, exposure := range unit.clientToolExposures() {
					if exposure.matches(identity) {
						timeline.RecordExposure(exposure.Definition, len(template.Messages)+1, false)
					}
				}
			}
		}
		suggestion := runtime.InSection(entry.Runtime.Key, runtime.DeferredToolsSection)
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
		for _, exposure := range window.ToolExposures() {
			if exposure.matches(identity) {
				template.ToolExposures = append(template.ToolExposures, model.ToolExposure{Definition: exposure.Definition, Baseline: true})
			}
		}
		timeline.Project(&template, identity)
	}
	return model.NewRequest(template)
}
