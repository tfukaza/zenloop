package sdk

import (
	"fmt"
	"maps"

	"github.com/tfukaza/zenloop/sdk/model"
)

func validateToolSession(m model.Model) (model.ToolSessionBinding, error) {
	validate := model.ToolHooksOf(m).ValidateToolSession
	if validate == nil {
		return model.ToolSessionBinding{}, nil
	}
	binding, err := validate()
	if err == nil && binding.Key == "" && binding.Value != "" {
		return model.ToolSessionBinding{}, fmt.Errorf("tool session binding has a value but no key")
	}
	return binding, err
}

func bindToolSession(bindings map[string]string, binding model.ToolSessionBinding) (map[string]string, bool, error) {
	if binding.Key == "" {
		return bindings, false, nil
	}
	if previous, bound := bindings[binding.Key]; bound {
		if previous != binding.Value {
			return nil, false, fmt.Errorf("tool protocol %q is fixed for the session", binding.Key)
		}
		return bindings, false, nil
	}
	next := make(map[string]string, len(bindings)+1)
	maps.Copy(next, bindings)
	next[binding.Key] = binding.Value
	return next, true, nil
}

func initialToolSessionBindings(definition *preparedDefinition) map[string]string {
	if binding := definition.toolBinding; binding.Key != "" {
		return map[string]string{binding.Key: binding.Value}
	}
	return nil
}
