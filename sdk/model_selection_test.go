package sdk_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

type selectionConfig struct{ provider, id string }

func (c selectionConfig) ProviderID() string { return c.provider }

type selectionClient struct {
	provider string
	calls    *[]string
}

func (c selectionClient) ProviderID() string { return c.provider }
func (c selectionClient) SelectModel(config model.Config) (model.Model, error) {
	cfg, ok := config.(selectionConfig)
	if !ok || cfg.provider != c.provider {
		return nil, fmt.Errorf("wrong provider configuration")
	}
	m := modelFunc(func(context.Context, model.Request) (model.Response, error) {
		*c.calls = append(*c.calls, c.provider+"/"+cfg.id)
		return completion("done"), nil
	})
	return &m, nil
}

func TestModelSelectionSetups(t *testing.T) {
	for _, setup := range []string{"fixed", "one provider", "multiple providers", "turn override"} {
		t.Run(setup, func(t *testing.T) {
			var calls []string
			first := selectionClient{"first", &calls}
			initial, err := first.SelectModel(selectionConfig{"first", "initial"})
			if err != nil {
				t.Fatal(err)
			}
			next, err := first.SelectModel(selectionConfig{"first", "next"})
			if err != nil {
				t.Fatal(err)
			}
			recipe := sdk.Agent{Parameters: agentctx.AgentParameters{Model: initial}}
			expected := []string{"first/initial", "first/next"}
			if setup == "multiple providers" {
				clients, err := model.NewClientSet(map[string]model.Client{"first": first, "second": selectionClient{"second", &calls}})
				if err != nil {
					t.Fatal(err)
				}
				initial, err = clients.SelectModel("first", selectionConfig{"first", "initial"})
				if err != nil {
					t.Fatal(err)
				}
				next, err = clients.SelectModel("second", selectionConfig{"second", "next"})
				if err != nil {
					t.Fatal(err)
				}
				recipe.Clients = clients
				recipe.Parameters.Model = initial
				expected[1] = "second/next"
				if !clients.Owns(initial) || !clients.Owns(next) || model.IdentityOf(next).Client != "second" {
					t.Fatal("lost registry provenance")
				}
			}
			if setup == "fixed" {
				expected[1] = expected[0]
			}
			if setup == "turn override" {
				turns := 0
				recipe.Callbacks.Configure = func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
					turns++
					if turns == 1 {
						return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &next}}, nil
					}
					return sdk.AgentUpdate{}, nil
				}
				expected = []string{"first/next", "first/initial"}
			}
			session := mustSession(t, recipe)
			for i := 0; i < 2; i++ {
				if i == 1 && (setup == "one provider" || setup == "multiple providers") {
					op, err := session.Update(t.Context(), sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &next}})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := op.Wait(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				if err := session.Start("hello"); err != nil {
					t.Fatal(err)
				}
				if _, err := session.Wait(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(calls, expected) {
				t.Fatalf("model calls %v, want %v", calls, expected)
			}
			if setup == "turn override" && session.Parameters().Model != initial {
				t.Fatal("turn override changed baseline")
			}
		})
	}
}
