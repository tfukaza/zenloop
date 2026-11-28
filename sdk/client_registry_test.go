package sdk_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestClientRegistryInheritanceAndSnapshots(t *testing.T) {
	client, _ := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	first, _ := model.NewClientSet(map[string]model.Client{"first": client})
	second, _ := model.NewClientSet(map[string]model.Client{"second": client})
	empty, _ := model.NewClientSet(nil)
	fake := modelFunc(func(_ context.Context, _ model.Request) (model.Response, error) { return completion("done"), nil })
	leaf := &sdk.Agent{Name: "leaf", Description: "shared recipe", Parameters: agentctx.AgentParameters{Model: fake}}
	root := sdk.Agent{Name: "root", Clients: first, Parameters: agentctx.AgentParameters{Model: fake}, Subagents: []*sdk.Agent{
		{Name: "left", Description: "first registry", Parameters: agentctx.AgentParameters{Model: fake}, Subagents: []*sdk.Agent{leaf}},
		{Name: "right", Description: "second registry", Clients: second, Parameters: agentctx.AgentParameters{Model: fake}, Subagents: []*sdk.Agent{leaf}},
		{Name: "empty", Description: "explicit empty", Clients: empty, Parameters: agentctx.AgentParameters{Model: fake}},
	}}
	root.Callbacks.Configure = func(c sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
		if c.Clients() != first || c.Definition.Clients != first {
			t.Error("configure lost invoking registry")
		}
		return sdk.AgentUpdate{}, nil
	}
	session := mustSession(t, root)
	snapshot := session.Definition()
	if session.Clients() != first || snapshot.Subagents[0].Subagents[0].Clients != first || snapshot.Subagents[1].Subagents[0].Clients != second || snapshot.Subagents[2].Clients != empty {
		t.Fatal("client inheritance mixed shared recipes")
	}
	snapshot.Clients = empty
	if session.Clients() != first {
		t.Fatal("recipe snapshot changed session registry")
	}
	if (tool.Context{Agent: &agentctx.Agent{ClientSet: first}}).Clients() != first {
		t.Fatal("tool context lost registry")
	}
	parents, err := session.Spawn(sdk.SpawnRequest{Name: "left", Instruction: "left"}, sdk.SpawnRequest{Name: "right", Instruction: "right"})
	if err != nil {
		t.Fatal(err)
	}
	left, err := parents[0].Spawn(sdk.SpawnRequest{Name: "leaf", Instruction: "leaf"})
	if err != nil {
		t.Fatal(err)
	}
	right, err := parents[1].Spawn(sdk.SpawnRequest{Name: "leaf", Instruction: "leaf"})
	if err != nil {
		t.Fatal(err)
	}
	if left[0].Clients() != first || right[0].Clients() != second {
		t.Fatal("spawn lost registry")
	}
	if err := session.Start("hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}

}

func TestToolReceivesInvokingClientRegistry(t *testing.T) {
	client, _ := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	clients, _ := model.NewClientSet(map[string]model.Client{"company": client})
	observed := make(chan *model.ClientSet, 1)
	session := mustSession(t, sdk.Agent{Clients: clients, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		if r.Messages().Len() == 1 {
			return batch(call("inspect-call", "inspect")), nil
		}
		return completion("done"), nil
	})}, Tools: []tool.Tool{tooltest.Fixture{Spec: spec("inspect"), Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		observed <- c.Clients()
		return tool.Text("done"), nil
	}}}})
	if err := session.Start("inspect registry"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-observed:
		if got != clients {
			t.Fatal("real tool context lost registry")
		}
	default:
		t.Fatal("tool was not invoked")
	}
}
