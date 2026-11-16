package integration_test

import (
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/provider"
)

func testConnection(t testing.TB, key string) provider.ConnectionConfig {
	t.Helper()
	const name = "ZENLOOP_INTEGRATION_KEY"
	t.Setenv(name, key)
	return provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: name}}
}
