package conversation_test

import (
	"context"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

func TestRejectedCatalogApplicationHasNoSuccessReminder(t *testing.T) {
	m := testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		t.Error("rejected-only update caused inference")
		return testkit.Completion("unexpected"), nil
	})
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("load_skill")}}})
	selected := []skill.Definition{{Name: "new", Description: "New", Instructions: "Read the instructions."}}
	patch := sdk.AgentUpdate{Skills: &selected}
	if _, err := s.Submit(t.Context(), sdk.Operation{Update: &patch, Urgency: messaging.Normal + 1}); err == nil {
		t.Fatal("invalid urgency accepted")
	}
	op, err := s.Submit(t.Context(), sdk.Operation{Update: &patch, Urgency: messaging.Urgent})
	if err != nil {
		t.Fatal(err)
	}
	if err := op.Wait(t.Context()); err == nil {
		t.Fatal("conflicting skill loader was accepted")
	}
	if err := s.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(s.Definition().Skills) != 0 || s.History().Len() != 0 {
		t.Fatal("failed application changed configuration or emitted a success notice")
	}
}
