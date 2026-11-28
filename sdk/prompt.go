package sdk

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// SystemPromptCallback computes behavioral guidance before each model call.
// Its output is the verbatim content of the system-prompt section.
type SystemPromptCallback func(ctx PromptContext) (string, error)

// SystemMetadataCallback computes environment metadata before each model call.
// Its output is the verbatim content of the system-metadata section.
type SystemMetadataCallback func(ctx PromptContext) (string, error)

// PromptContext supplies independent configuration and immutable history views.
// Opaque provider replay data remains immutable and shared.
type PromptContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	Messages  model.List[model.Message]
	ModelCall int // One-based index of the upcoming call within this task.
}

// StaticSystemPrompt adapts fixed guidance to the prompt callback contract.
func StaticSystemPrompt(text string) SystemPromptCallback {
	return func(PromptContext) (string, error) { return text, nil }
}

// DefaultSystemMetadata describes the configured agent and working
// directory. Call it from a custom callback to extend the default metadata.
func DefaultSystemMetadata(ctx PromptContext) (string, error) {
	return defaultSystemMetadata(ctx.Agent.Name, ctx.Agent.Session.WorkingDir), nil
}

func defaultSystemMetadata(name, workingDir string) string {
	var b strings.Builder
	if name != "" {
		b.WriteString("Agent definition: ")
		writePromptText(&b, name)
		b.WriteByte('\n')
	}
	b.WriteString("Working directory: ")
	writePromptText(&b, workingDir)
	return b.String()
}

func writePromptText(b *strings.Builder, text string) {
	_ = xml.EscapeText(b, []byte(text))
}

func renderCapabilities(tools []model.ToolDefinition, catalog *skill.Catalog) (string, error) {
	var b strings.Builder
	b.WriteString("<tools>\n")
	for _, definition := range tools {

		b.WriteString("<tool>\n<name>")
		writePromptText(&b, definition.Name())
		b.WriteString("</name>\n<description>")
		writePromptText(&b, definition.Description())
		b.WriteString("</description>\n<output_schema>")
		output, err := json.Marshal(definition.OutputSchema())
		if err != nil {
			return "", err
		}
		writePromptText(&b, string(output))
		b.WriteString("</output_schema>\n</tool>\n")
	}
	b.WriteString("</tools>\n<skills>\n")
	if catalog != nil {
		for _, entry := range catalog.Skills() {
			if entry.Instructions == "" {
				continue
			}
			b.WriteString("<skill>\n<name>")
			writePromptText(&b, entry.Name)
			b.WriteString("</name>\n<description>")
			writePromptText(&b, entry.Description)
			b.WriteString("</description>\n</skill>\n")
		}
	}
	b.WriteString("</skills>")
	return b.String(), nil
}

func (a *Session) composeSystemPrompt(ctx context.Context, run *Task, call int, history []model.Message, definition *preparedDefinition, continuation *string) (string, []model.ToolDefinition, error) {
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
	var metadata string
	if definition.callbacks.SystemMetadata != nil {
		var err error
		metadata, err = definition.callbacks.SystemMetadata(promptContext())
		if err != nil {
			return "", nil, fmt.Errorf("system metadata callback: %w", err)
		}
	} else {
		metadata = defaultSystemMetadata(definition.name, a.session.WorkingDir())
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	descriptionContext := tool.DescriptionContext{Context: ctx, AllowTool: func(name string) bool { return allowsBridgeTool(definition, name) }}
	if definition.dynamicDescriptions {
		descriptionContext.Agent = a.agentContext(definition)
	}
	capabilities, definitions, err := a.discoveryPrompt(definition, descriptionContext)
	if err != nil {
		return "", nil, err
	}
	_, canLoadSkill := definition.tools.Lookup(skill.LoadSkillName)
	if definition.resources.HasFiles("skills://") {
		metadata += "\nSkills are available at skills://. List directories and read skill files there."
		if canLoadSkill {
			metadata += " Use load_skill for instructions and resource paths."
		}
	}
	if _, ok := definition.tools.Lookup(skill.RunSkillScriptName); ok && canLoadSkill && !definition.deferredNames[skill.RunSkillScriptName] {
		metadata += "\nUse run_skill_script to invoke compiled scripts described by load_skill."
	}
	var continuationSection string
	if continuation != nil {
		continuationSection = "\n<task-continuation>\n" + *continuation + "\n</task-continuation>"
	}
	return "<system-prompt>\n" + guidance + "\n</system-prompt>\n<system-metadata>\n" + metadata + "\n</system-metadata>\n" + capabilities + continuationSection + "\n" + agentIdentity(a.id), definitions, nil
}

// Clients returns the invoking agent's immutable provider client registry.
func (c PromptContext) Clients() *model.ClientSet { return c.Agent.Clients() }
