package code

import (
	"context"
	"fmt"
	"sort"

	"github.com/tfukaza/zenloop/sdk/model"
)

// modelConstructors contains only adapters selected by the harness build tags.
var modelConstructors = map[string]func(ModelDefinition) (model.Config, error){}
var clientConstructors = map[string]func(ClientDefinition) (model.Client, error){}

// Providers returns compiled adapter names in lexical order.
func Providers() []string {
	names := make([]string, 0, len(clientConstructors))
	for name := range clientConstructors {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// SelectModel selects a model through the session registry without inference.
func SelectModel(ctx context.Context, selected ModelDefinition, clients *model.ClientSet) (model.Model, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	all := clients.All()
	if selected.Client == "" && len(all) == 1 {
		for name := range all {
			selected.Client = name
		}
	}
	client, ok := all[selected.Client]
	if !ok {
		return nil, fmt.Errorf("choose a registered client; %q is not registered", selected.Client)
	}
	kind := client.ProviderID()
	constructor, ok := modelConstructors[kind]
	if !ok {
		return nil, fmt.Errorf("provider %q is not compiled in", kind)
	}
	if err := selected.validateReasoningFor(kind); err != nil {
		return nil, err
	}
	config, err := constructor(selected)
	if err != nil {
		return nil, err
	}
	bound, err := clients.SelectModel(selected.Client, config)
	if err != nil {
		return nil, err
	}
	return bound, nil
}

// NewModelOptions returns an empty provider-specific options value for a compiled
// adapter. File adapters may populate it before passing it to SelectModel.
func NewModelOptions(provider string) (any, error) {
	factory, ok := modelOptions[provider]
	if !ok {
		return nil, fmt.Errorf("provider %q is not compiled in", provider)
	}
	return factory(), nil
}

var modelOptions = map[string]func() any{}

func typedModelOptions[T any](value any) (T, error) {
	var zero T
	if value == nil {
		return zero, nil
	}
	switch v := value.(type) {
	case T:
		return v, nil
	case *T:
		if v != nil {
			return *v, nil
		}
	}
	return zero, fmt.Errorf("invalid model options type %T; want %T", value, zero)
}

// validateReasoning rejects controls belonging to a different provider.
func (d ModelDefinition) validateReasoningFor(selected string) error {
	if d.ReasoningEffort != "" && selected != "openai" && selected != "inception" && selected != "openrouter" {
		return fmt.Errorf("model.reasoning_effort is not supported by provider %q", selected)
	}
	if d.Effort != "" && selected != "anthropic" {
		return fmt.Errorf("model.effort is not supported by provider %q", selected)
	}
	if d.ThinkingLevel != "" && selected != "google" {
		return fmt.Errorf("model.thinking_level is not supported by provider %q", selected)
	}
	return nil
}

func (d ModelDefinition) hasSelection() bool {
	return d.ID != "" || d.Client != "" || d.Options != nil || d.ReasoningEffort != "" || d.Effort != "" || d.ThinkingLevel != ""
}
