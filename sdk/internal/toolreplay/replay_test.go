package toolreplay

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

type unusedModel struct{}

func (unusedModel) ModelID() string { return "unused" }

func (unusedModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{}, errors.New("unexpected model call")
}

func TestToolExposureBeforeResetCannotAuthorizeExecution(t *testing.T) {
	schema := deferredDefinition(t, "lookup")
	m := unusedModel{}
	for _, tc := range []struct {
		position int
		exposed  bool
	}{
		{1, false},
		{3, true},
	} {
		req, err := model.NewPreparedRequest(m, model.NewRequest(model.RequestInput{
			ToolReplayStart: 2,
			ToolExposures:   []model.ToolExposure{{BeforeMessage: tc.position, Definition: schema}},
		}))
		if err != nil {
			t.Fatal(err)
		}
		var timeline Timeline
		_, exposed := timeline.AfterResponse(model.IdentityOf(m), []model.ToolDefinition{schema}, req, nil)
		if exposed[schema.Name()] != tc.exposed {
			t.Fatalf("exposure at %d across restart at 2 = %t", tc.position, exposed[schema.Name()])
		}
	}
}

func TestProjectRetainsToolPositionsAcrossPrefixRestart(t *testing.T) {
	identity := model.Identity{Provider: "test", Model: "model"}
	lookup := deferredDefinition(t, "lookup")
	carry := deferredDefinition(t, "carry")
	next := deferredDefinition(t, "next")
	baseline := deferredDefinition(t, "baseline")
	var timeline Timeline
	timeline.Add(&State{Model: identity, Reset: true, Leading: []model.ToolDefinition{lookup}, Loaded: []model.ToolDefinition{lookup}}, identity, 0)
	timeline.Add(&State{Model: identity, Reset: true, RestartedPrefix: true, Leading: []model.ToolDefinition{carry}, Carried: []model.ToolDefinition{carry}}, identity, 2)

	req := model.RequestInput{
		Messages:      make([]model.Message, 4),
		Tools:         []model.ToolDefinition{carry, next},
		ToolExposures: []model.ToolExposure{{Definition: baseline, Baseline: true}},
	}
	timeline.Project(&req, identity)
	wantExposures := []model.ToolExposure{
		{Definition: baseline, Baseline: true},
		{Definition: carry, BeforeMessage: 2, Baseline: true},
	}
	if req.ToolReplayStart != 2 || !slices.Equal(req.Tools, []model.ToolDefinition{carry}) ||
		!slices.Equal(req.ActiveTools, []model.ToolDefinition{carry, next}) ||
		!slices.Equal(req.ToolExposures, wantExposures) {
		t.Fatalf("unexpected projection: %+v", req)
	}
	wantUpdates := []model.ToolUpdate{{BeforeMessage: 4, Added: model.NewList([]model.ToolDefinition{next})}}
	if !slices.EqualFunc(req.ToolUpdates, wantUpdates, model.ToolUpdate.Equal) {
		t.Fatalf("unexpected retained updates: %+v", req.ToolUpdates)
	}
}

func deferredDefinition(t *testing.T, name string) model.ToolDefinition {
	t.Helper()
	definition, err := model.NewToolDefinition(model.ToolDefinitionInput{
		Name: name, Deferred: true, Parameters: map[string]any{"type": "object"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return definition
}
