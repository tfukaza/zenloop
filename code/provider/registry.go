// Package provider binds the SDK adapters selected by ZenLoop Code's build tags.
package provider

import (
	"fmt"
	"maps"
	"slices"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
)

// ModelSettings are the generation settings passed to a provider adapter.
type ModelSettings struct {
	ID                       string
	MaxOutputTokens          int
	InputContextWindowTokens int64
	Discovery                model.ToolDiscoveryMode
	ReasoningEffort          string
	Effort                   string
	ThinkingLevel            string
	Options                  any
}

// Adapter constructs SDK clients and their typed model configuration.
type Adapter struct {
	NewClient       func(baseURL string, connection provider.ConnectionConfig) (model.Client, error)
	NewModelConfig  func(ModelSettings) (model.Config, error)
	NewModelOptions func() any
}

var adapters = make(map[string]Adapter)

// Names returns the compiled provider IDs in lexical order.
func Names() []string {
	return slices.Sorted(maps.Keys(adapters))
}

// Lookup returns the adapter compiled for a provider ID.
func Lookup(id string) (Adapter, bool) {
	adapter, ok := adapters[id]
	return adapter, ok
}

func register[Options any, Config model.Config](
	id string,
	newClient func(string, provider.ConnectionConfig) (model.Client, error),
	newModelConfig func(ModelSettings, Options) Config,
) {
	adapters[id] = Adapter{
		NewClient:       newClient,
		NewModelOptions: func() any { return new(Options) },
		NewModelConfig: func(settings ModelSettings) (model.Config, error) {
			options, err := typedOptions[Options](settings.Options)
			if err != nil {
				return nil, err
			}
			return newModelConfig(settings, options), nil
		},
	}
}

func typedOptions[T any](value any) (T, error) {
	var zero T
	switch options := value.(type) {
	case nil:
		return zero, nil
	case T:
		return options, nil
	case *T:
		if options != nil {
			return *options, nil
		}
	}
	return zero, fmt.Errorf("invalid model options type %T; want %T", value, zero)
}
