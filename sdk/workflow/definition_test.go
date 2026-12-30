package workflow_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/workflow"
)

type referenceCheck struct {
	reference string
	agentOnly bool
}

func TestValidateStepsPassesReferenceRequirements(t *testing.T) {
	invoke := func(definition, reuse string) *workflow.Invoke {
		return &workflow.Invoke{Definition: definition, Reuse: reuse}
	}
	steps := []workflow.Step{
		{Name: "plain", Invoke: invoke("a", "")},
		{Name: "kept", Invoke: invoke("b", "slot")},
		{Name: "ordered", Sequence: []workflow.Step{{Name: "one", Invoke: invoke("c", "")}}},
		{Name: "together", Parallel: []workflow.Step{{Name: "one", Invoke: invoke("d", "other")}}},
		{Name: "choice", If: &workflow.If{
			Condition: workflow.Condition{Value: "inputs.ready", Equals: true},
			Then:      []workflow.Step{{Name: "yes", Invoke: invoke("e", "")}},
			Else:      []workflow.Step{{Name: "no", Invoke: invoke("f", "")}},
		}},
		{Name: "loop", Repeat: &workflow.Repeat{
			Limit: 1,
			Steps: []workflow.Step{{Name: "again", Invoke: invoke("g", "slot")}},
			Until: workflow.Condition{Value: "steps.again.text", Equals: "done"},
		}},
	}
	var seen []referenceCheck
	err := workflow.ValidateSteps(steps, func(reference string, agentOnly bool) error {
		seen = append(seen, referenceCheck{reference, agentOnly})
		return nil
	})
	want := []referenceCheck{{"a", false}, {"b", true}, {"c", false}, {"d", true}, {"e", false}, {"f", false}, {"g", true}}
	if err != nil || !slices.Equal(seen, want) {
		t.Fatalf("checked %+v, %v; want %+v", seen, err, want)
	}

	rejected := errors.New("not available")
	for _, tc := range []struct{ reference, location string }{
		{"b", `step "kept": `},
		{"g", `step "loop": step "again": `},
	} {
		err := workflow.ValidateSteps(steps, func(reference string, _ bool) error {
			if reference == tc.reference {
				return rejected
			}
			return nil
		})
		if !errors.Is(err, rejected) || !strings.HasPrefix(err.Error(), tc.location) {
			t.Fatalf("rejecting %s returned %v", tc.reference, err)
		}
	}

	checked := false
	err = workflow.ValidateSteps([]workflow.Step{{Name: "kept", Invoke: invoke("a", "1slot")}}, func(string, bool) error {
		checked = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), `invalid reuse name "1slot"`) || checked {
		t.Fatalf("invalid reuse name: %v, reference checked: %t", err, checked)
	}
}

func TestValidateTeam(t *testing.T) {
	team := func(edit func(*workflow.Team)) *workflow.Team {
		value := &workflow.Team{Name: "review", Lead: "lead", Roles: []workflow.TeamRole{
			{Name: "lead", Agent: "a", Instruction: "Summarize."},
			{Name: "peer", Agent: "b", Instruction: "Review."},
		}}
		if edit != nil {
			edit(value)
		}
		return value
	}
	var seen []referenceCheck
	err := workflow.ValidateTeam(team(nil), func(reference string, agentOnly bool) error {
		seen = append(seen, referenceCheck{reference, agentOnly})
		return nil
	})
	if want := []referenceCheck{{"a", true}, {"b", true}}; err != nil || !slices.Equal(seen, want) {
		t.Fatalf("checked %+v, %v; want %+v", seen, err, want)
	}

	rejected := errors.New("not an agent")
	accept := func(string, bool) error { return nil }
	for _, tc := range []struct {
		name  string
		edit  func(*workflow.Team)
		check workflow.CheckReference
		want  string
	}{
		{"repeated role", func(team *workflow.Team) { team.Roles[1].Name = "lead" }, accept, `invalid or duplicate role "lead"`},
		{"role name", func(team *workflow.Team) { team.Roles[1].Name = "1st" }, accept, `invalid or duplicate role "1st"`},
		{"blank instruction", func(team *workflow.Team) { team.Roles[1].Instruction = " " }, accept, `role "peer" requires an instruction`},
		{"undeclared lead", func(team *workflow.Team) { team.Lead = "absent" }, accept, `lead "absent" is not a declared role`},
		{"rejected reference", nil, func(reference string, _ bool) error {
			if reference == "b" {
				return rejected
			}
			return nil
		}, `role "peer": not an agent`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := workflow.ValidateTeam(team(tc.edit), tc.check)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("team validation returned %v, want %q", err, tc.want)
			}
		})
	}
}

func TestValidName(t *testing.T) {
	for name, valid := range map[string]bool{
		"a": true, "A1_b-c": true,
		"": false, "1a": false, "-a": false, "_a": false, "a.b": false, "a b": false, "é": false,
	} {
		if workflow.ValidName(name) != valid {
			t.Errorf("ValidName(%q) = %t", name, !valid)
		}
	}
}
