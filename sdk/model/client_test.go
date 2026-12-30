package model_test

import (
	"context"
	"errors"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

type plainConfig struct{ model string }

func (plainConfig) ProviderID() string { return "plain" }

type otherConfig struct{}

func (otherConfig) ProviderID() string { return "other" }

// plainClient selects a model named by its configuration and, like a provider
// adapter, rejects a configuration without a model ID.
type plainClient struct{}

func (*plainClient) ProviderID() string { return "plain" }
func (*plainClient) SelectModel(config model.Config) (model.Model, error) {
	selected, ok := config.(plainConfig)
	if !ok || selected.model == "" {
		return nil, errors.New("plain: model ID is required")
	}
	return plainModel(selected.model), nil
}

type plainModel string

func (m plainModel) ModelID() string { return string(m) }
func (plainModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{}, nil
}

func TestClientSetOwnsNamesAndMaps(t *testing.T) {
	client := &plainClient{}
	input := map[string]model.Client{"company": client, "Company": client, " company ": client}
	clients, err := model.NewClientSet(input)
	if err != nil {
		t.Fatal(err)
	}
	delete(input, "company")
	delete(clients.All(), "Company")
	for _, name := range []string{"company", "Company", " company "} {
		selected, err := clients.SelectModel(name, plainConfig{model: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if selected.ModelID() != "test" || !clients.Owns(selected) {
			t.Fatal("binding lost identity")
		}
		other, _ := model.NewClientSet(map[string]model.Client{"company": client})
		if other.Owns(selected) {
			t.Fatal("binding belongs to another registry")
		}
	}
	for _, config := range []model.Config{nil, (*plainConfig)(nil), otherConfig{}, plainConfig{}} {
		if _, err := clients.SelectModel("company", config); err == nil {
			t.Fatalf("invalid config %T accepted", config)
		}
	}
	if _, err := clients.SelectModel("missing", plainConfig{model: "test"}); err == nil {
		t.Fatal("missing name accepted")
	}
	var empty *model.ClientSet
	if len(empty.All()) != 0 {
		t.Fatal("nil set is not empty")
	}
	if _, err := empty.SelectModel("company", plainConfig{model: "test"}); err == nil {
		t.Fatal("nil selection accepted")
	}
	for _, input := range []map[string]model.Client{{" ": client}, {"nil": nil}, {"nil": (*plainClient)(nil)}} {
		if _, err := model.NewClientSet(input); err == nil {
			t.Fatal("invalid registry accepted")
		}
	}
}

func TestSelectionPreservesOptionalResetCapability(t *testing.T) {
	clients, _ := model.NewClientSet(map[string]model.Client{"plain": &plainClient{}})
	selected, err := clients.SelectModel("plain", plainConfig{model: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := selected.(model.ContextResetter); ok {
		t.Fatal("selection invented a reset capability")
	}
	if _, err := selected.(model.InputTokenCounter).CountInputTokens(t.Context(), model.NewRequest(model.RequestInput{})); err != model.ErrTokenCountingUnsupported {
		t.Fatal(err)
	}
}
