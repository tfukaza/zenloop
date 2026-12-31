package conversation_test

import (
	"context"
	"errors"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestCheckpointBindsEffectiveConfiguration(t *testing.T) {
	recipe := &sdk.Agent{Name: "durable", Parameters: agentctx.AgentParameters{SystemPrompt: "saved behavior", Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{}, errors.New("restore must not run inference")
	})}}
	var saved sdk.RestoreState
	cfg := sdk.SessionConfig{WorkingDir: t.TempDir(), Checkpoint: func(record sdk.Checkpoint) error {
		if record.Agent != nil {
			saved.Agents = []sdk.AgentCheckpoint{*record.Agent}
		}
		return nil
	}}
	session, err := sdk.NewSession(t.Context(), recipe, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	changed := *recipe
	changed.Parameters.SystemPrompt = "different behavior"
	if restored, err := sdk.RestoreSession(t.Context(), &changed, cfg, saved); err == nil {
		_ = restored.Close(t.Context())
		t.Fatal("restored an agent under a different effective system prompt")
	}
}
