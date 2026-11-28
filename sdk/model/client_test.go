package model_test

import (
	"context"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func TestClientSetOwnsNamesAndMaps(t *testing.T) {
	client, err := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		t.Fatal(err)
	}
	input := map[string]model.Client{"company": client, "Company": client, " company ": client}
	clients, err := model.NewClientSet(input)
	if err != nil {
		t.Fatal(err)
	}
	delete(input, "company")
	delete(clients.All(), "Company")
	for _, name := range []string{"company", "Company", " company "} {
		selected, err := clients.SelectModel(name, openai.ModelConfig{Model: "test"})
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
	for _, config := range []model.Config{nil, (*openai.ModelConfig)(nil), anthropic.ModelConfig{Model: "test"}, openai.ModelConfig{Model: ""}} {
		if _, err := clients.SelectModel("company", config); err == nil {
			t.Fatalf("invalid config %T accepted", config)
		}
	}
	if _, err := clients.SelectModel("missing", openai.ModelConfig{Model: "test"}); err == nil {
		t.Fatal("missing name accepted")
	}
	var empty *model.ClientSet
	if len(empty.All()) != 0 {
		t.Fatal("nil set is not empty")
	}
	if _, err := empty.SelectModel("company", openai.ModelConfig{Model: "test"}); err == nil {
		t.Fatal("nil selection accepted")
	}
	for _, input := range []map[string]model.Client{{" ": client}, {"nil": nil}, {"nil": (*openai.Client)(nil)}} {
		if _, err := model.NewClientSet(input); err == nil {
			t.Fatal("invalid registry accepted")
		}
	}
}

type plainConfig struct{}

func (plainConfig) ProviderID() string { return "plain" }

type plainClient struct{}

func (plainClient) ProviderID() string                            { return "plain" }
func (plainClient) SelectModel(model.Config) (model.Model, error) { return plainModel{}, nil }

type plainModel struct{}

func (plainModel) ModelID() string { return "plain" }
func (plainModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{}, nil
}
func TestSelectionPreservesOptionalResetCapability(t *testing.T) {
	clients, _ := model.NewClientSet(map[string]model.Client{"plain": plainClient{}})
	selected, err := clients.SelectModel("plain", plainConfig{})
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

type wrongOpenAIConfig struct{}

func (wrongOpenAIConfig) ProviderID() string { return "openai" }
func TestAdapterRejectsWrongConcreteConfiguration(t *testing.T) {
	client, _ := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	clients, _ := model.NewClientSet(map[string]model.Client{"company": client})
	if _, err := clients.SelectModel("company", wrongOpenAIConfig{}); err == nil {
		t.Fatal("wrong concrete config accepted")
	}
}
