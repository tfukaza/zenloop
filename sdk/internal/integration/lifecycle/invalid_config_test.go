package lifecycle_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/tool"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestInvalidConfiguration(t *testing.T) {
	for _, cfg := range []sdk.Agent{
		{},
		{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(nil), MaxModelCalls: -1}},
		{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(nil), MaxConcurrentTools: -1}},
		{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(nil), ToolTimeout: -time.Second}},
		{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(nil)}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("same")}, tooltest.Fixture{Spec: testkit.Spec("same")}}},
	} {
		_, err := sdk.NewSession(context.Background(), &cfg, sdk.SessionConfig{})
		var configErr *sdk.ConfigError
		if !errors.As(err, &configErr) {
			t.Fatalf("expected ConfigError, got %v", err)
		}
	}
}
