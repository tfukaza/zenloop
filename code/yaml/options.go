package yaml

import (
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"strings"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/model"
	yamlv3 "go.yaml.in/yaml/v3"
)

func resolveModelOptions(config *code.Config, host *model.ClientSet) error {
	definitions := config.Clients
	if host != nil {
		definitions = make(map[string]code.ClientDefinition)
		for name, c := range host.All() {
			definitions[name] = code.ClientDefinition{Provider: c.ProviderID()}
		}
	} else if definitions == nil {
		definitions = code.DefaultClientDefinitions()
	}
	base := config.Defaults.Model.Client
	resolve := func(update *agentrecipe.AgentConfigUpdate) error {
		provider := base
		if update.Model.Client != nil {
			provider = update.Model.Client
		}
		decode := func(model *agentrecipe.ModelOverrides, inherit *string) error {
			if model.Options == nil {
				return nil
			}
			selected := inherit
			if model.Client != nil {
				selected = model.Client
			}
			if selected == nil {
				names := make([]string, 0, len(definitions))
				for name := range definitions {
					names = append(names, name)
				}
				if len(names) == 1 {
					selected = &names[0]
				} else {
					return fmt.Errorf("model options require provider")
				}
			}
			definition, ok := definitions[*selected]
			if !ok {
				return fmt.Errorf("model client %q is not configured", *selected)
			}
			options, err := code.NewModelOptions(definition.Provider)
			if err != nil {
				return err
			}
			data, err := yamlv3.Marshal(model.Options)
			if err != nil {
				return err
			}
			decoder := yamlv3.NewDecoder(strings.NewReader(string(data)))
			decoder.KnownFields(true)
			if err := decoder.Decode(options); err != nil {
				return fmt.Errorf("model options: %w", err)
			}
			model.Options = options
			return nil
		}
		if err := decode(&update.Model, provider); err != nil {
			return err
		}
		return decode(&update.Compaction.Model, provider)
	}
	if err := resolve(&config.Defaults); err != nil {
		return err
	}
	if err := resolve(&config.Root); err != nil {
		return err
	}
	for name, value := range config.Agents {
		if err := resolve(&value); err != nil {
			return fmt.Errorf("agent %s: %w", name, err)
		}
		config.Agents[name] = value
	}
	return nil
}
