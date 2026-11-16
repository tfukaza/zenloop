package yaml

import (
	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"testing"
)

func testClientSet(t *testing.T, connection provider.ConnectionConfig, baseURL string) *model.ClientSet {
	t.Helper()
	bindings, err := code.ConfigureClients(code.Bindings{}, map[string]code.ClientDefinition{"openai": {Provider: "openai", BaseURL: baseURL, Connection: connection}})
	if err != nil {
		t.Fatal(err)
	}
	return bindings.Clients
}
