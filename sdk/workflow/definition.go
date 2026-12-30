// Package workflow defines host-independent agent teams and workflows.
package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk"
)

var definitionName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)

// ValidName reports whether name can identify a team, workflow, role, step, or
// reuse slot: an ASCII letter followed by letters, digits, underscores, or hyphens.
func ValidName(name string) bool { return definitionName.MatchString(name) }

// Team declares a lead and the ordered roles that participate in a run.
type Team struct {
	Name        string     `yaml:"name"`
	Description string     `yaml:"description"`
	Lead        string     `yaml:"lead"`
	Roles       []TeamRole `yaml:"roles"`
}

// TeamRole identifies a participating agent and its assignment.
type TeamRole struct {
	Name        string `yaml:"name"`
	Agent       string `yaml:"agent"`
	Instruction string `yaml:"instruction"`
}

// Workflow declares an ordered program over named inputs and results. Inputs
// maps each input name to its default; a nil default makes the input required.
type Workflow struct {
	Name        string            `yaml:"name"`
	Description string            `yaml:"description"`
	Inputs      map[string]any    `yaml:"inputs"`
	Steps       []Step            `yaml:"steps"`
	Output      map[string]string `yaml:"output"`
}

// Step has exactly one of Invoke, Sequence, Parallel, If, or Repeat.
type Step struct {
	Name     string  `yaml:"name"`
	Invoke   *Invoke `yaml:"invoke"`
	Sequence []Step  `yaml:"sequence"`
	Parallel []Step  `yaml:"parallel"`
	If       *If     `yaml:"if"`
	Repeat   *Repeat `yaml:"repeat"`
}

// Invoke runs the definition that the host's resolver selects for Definition,
// with explicit input bindings. Invocations that name the same Reuse slot share
// one agent.
type Invoke struct {
	Definition  string            `yaml:"definition"`
	Instruction string            `yaml:"instruction"`
	Inputs      map[string]string `yaml:"inputs"`
	Reuse       string            `yaml:"reuse"`
}

// If selects a branch from a condition over named data.
type If struct {
	Condition Condition `yaml:"condition"`
	Then      []Step    `yaml:"then"`
	Else      []Step    `yaml:"else"`
}

// Repeat runs its body until the condition succeeds or the limit is exhausted.
type Repeat struct {
	Limit int       `yaml:"limit"`
	Steps []Step    `yaml:"steps"`
	Until Condition `yaml:"until"`
}

// Condition compares a named value with a literal or combines conditions.
type Condition struct {
	Value  string      `yaml:"value"`
	Equals any         `yaml:"equals"`
	All    []Condition `yaml:"all"`
	Any    []Condition `yaml:"any"`
}

// RunTarget identifies a selected workflow, agent recipe, or team recipe.
type RunTarget struct {
	Workflow *Workflow
	Agent    string
	// Members is nonnil for a team, including a lead-only team.
	Members []sdk.SpawnRequest
}

// Program holds the validated, resolved definitions for a run.
type Program struct {
	Root    string
	Targets map[string]RunTarget
}

// Validate checks a resolved program before execution.
func (p *Program) Validate() error {
	if p == nil || p.Targets[p.Root].Workflow == nil {
		return fmt.Errorf("workflow root is missing")
	}
	active, done := map[string]bool{}, map[string]bool{}
	var visit func(string) error
	visit = func(id string) error {
		if active[id] {
			return fmt.Errorf("composition cycle at %s", id)
		}
		if done[id] {
			return nil
		}
		target, found := p.Targets[id]
		if !found {
			return fmt.Errorf("unknown definition %q", id)
		}
		if target.Workflow == nil {
			return nil
		}
		active[id] = true
		if err := ValidateSteps(target.Workflow.Steps, func(child string, agentOnly bool) error {
			linked, found := p.Targets[child]
			if !found {
				return fmt.Errorf("unknown definition %q", child)
			}
			if agentOnly && (linked.Workflow != nil || linked.Agent == "" || linked.Members != nil) {
				return fmt.Errorf("%q must resolve to Agent", child)
			}
			return visit(child)
		}); err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		if err := ValidateBindings(target.Workflow); err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		if err := WalkSteps(target.Workflow.Steps, func(step Step) error {
			call := step.Invoke
			if call == nil {
				return nil
			}
			linked := p.Targets[call.Definition].Workflow
			if linked == nil {
				return nil
			}
			if call.Instruction != "" {
				return fmt.Errorf("step %s must use named inputs for a workflow", step.Name)
			}
			if err := validateInputNames(linked.Inputs, call.Inputs); err != nil {
				return fmt.Errorf("step %s: %w", step.Name, err)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}

		delete(active, id)
		done[id] = true
		return nil
	}
	return visit(p.Root)
}

func validateInputNames[V any](declared map[string]any, supplied map[string]V) error {
	for name := range supplied {
		if _, ok := declared[name]; !ok {
			return fmt.Errorf("undeclared input %q", name)
		}
	}
	for name, fallback := range declared {
		if _, ok := supplied[name]; !ok && fallback == nil {
			return fmt.Errorf("required input %q is missing", name)
		}
	}
	return nil
}

// CheckReference reports whether a definition reference can be used where it
// appears. agentOnly is set where only an agent is valid: a team role, and a
// step that reuses one agent across invocations.
type CheckReference func(reference string, agentOnly bool) error

// ValidateTeam checks role names, assignments, and references.
func ValidateTeam(team *Team, check CheckReference) error {
	seen := make(map[string]bool)
	for _, role := range team.Roles {
		if !ValidName(role.Name) || seen[role.Name] {
			return fmt.Errorf("invalid or duplicate role %q", role.Name)
		}
		seen[role.Name] = true
		if strings.TrimSpace(role.Instruction) == "" {
			return fmt.Errorf("role %q requires an instruction", role.Name)
		}
		if err := check(role.Agent, true); err != nil {
			return fmt.Errorf("role %q: %w", role.Name, err)
		}
	}
	if !seen[team.Lead] {
		return fmt.Errorf("lead %q is not a declared role", team.Lead)
	}
	return nil
}

// ValidateSteps checks a step tree and passes each reference to check.
func ValidateSteps(steps []Step, check CheckReference) error {
	if len(steps) == 0 {
		return fmt.Errorf("step list is empty")
	}
	seen := make(map[string]bool)
	for _, step := range steps {
		if !ValidName(step.Name) || seen[step.Name] {
			return fmt.Errorf("invalid or duplicate step %q", step.Name)
		}
		seen[step.Name] = true
		if err := validateStep(step, check); err != nil {
			return fmt.Errorf("step %q: %w", step.Name, err)
		}
	}
	return nil
}

func validateStep(step Step, check CheckReference) error {
	n := 0
	for _, set := range []bool{step.Invoke != nil, step.Sequence != nil, step.Parallel != nil, step.If != nil, step.Repeat != nil} {
		if set {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("exactly one of invoke, sequence, parallel, if, or repeat is required")
	}
	switch {
	case step.Invoke != nil:
		reused := step.Invoke.Reuse != ""
		if reused && !ValidName(step.Invoke.Reuse) {
			return fmt.Errorf("invalid reuse name %q", step.Invoke.Reuse)
		}
		return check(step.Invoke.Definition, reused)
	case step.Sequence != nil:
		return ValidateSteps(step.Sequence, check)
	case step.Parallel != nil:
		return ValidateSteps(step.Parallel, check)
	case step.If != nil:
		if err := validateCondition(step.If.Condition); err != nil {
			return err
		}
		if err := ValidateSteps(step.If.Then, check); err != nil {
			return err
		}
		if step.If.Else != nil {
			return ValidateSteps(step.If.Else, check)
		}
	case step.Repeat != nil:
		if step.Repeat.Limit < 1 {
			return fmt.Errorf("repeat requires a positive limit")
		}
		if err := validateCondition(step.Repeat.Until); err != nil {
			return err
		}
		return ValidateSteps(step.Repeat.Steps, check)
	}
	return nil
}

func validateCondition(condition Condition) error {
	n := 0
	for _, set := range []bool{condition.Value != "", condition.All != nil, condition.Any != nil} {
		if set {
			n++
		}
	}
	if n != 1 || ((condition.Value != "") != (condition.Equals != nil)) ||
		(condition.All != nil && len(condition.All) == 0) || (condition.Any != nil && len(condition.Any) == 0) {
		return fmt.Errorf("condition must compare a value or combine nonempty all/any conditions")
	}
	for _, group := range [][]Condition{condition.All, condition.Any} {
		for _, child := range group {
			if err := validateCondition(child); err != nil {
				return err
			}
		}
	}
	return nil
}

// WalkSteps visits steps in declaration order, including nested blocks.
func WalkSteps(steps []Step, visit func(Step) error) error {
	for _, step := range steps {
		if err := visit(step); err != nil {
			return err
		}
		for _, children := range workflowBlocks(step) {
			if err := WalkSteps(children, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func workflowBlocks(step Step) [][]Step {
	switch {
	case step.If != nil:
		return [][]Step{step.If.Then, step.If.Else}
	case step.Repeat != nil:
		return [][]Step{step.Repeat.Steps}
	case step.Parallel != nil:
		return [][]Step{step.Parallel}
	default:
		return [][]Step{step.Sequence}
	}
}

// ValidateBindings checks binding scopes and reuse constraints.
func ValidateBindings(flow *Workflow) error {
	slots := map[string]string{}
	var validate func([]Step, map[string]bool, map[string]bool, bool) error
	check := func(ref string, visible, previous map[string]bool) error {
		parts := strings.Split(ref, ".")
		if len(parts) < 2 || slices.Contains(parts, "") {
			return fmt.Errorf("invalid binding %q", ref)
		}
		switch parts[0] {
		case "inputs":
			if _, ok := flow.Inputs[parts[1]]; ok {
				return nil
			}
		case "steps":
			if visible[parts[1]] {
				return nil
			}
		case "previous":
			if previous[parts[1]] {
				return nil
			}
		}
		return fmt.Errorf("binding %q is outside its scope", ref)
	}
	var condition func(Condition, map[string]bool, map[string]bool) error
	condition = func(c Condition, visible, previous map[string]bool) error {
		if c.Value != "" {
			if _, err := json.Marshal(c.Equals); err != nil {
				return err
			}
			return check(c.Value, visible, previous)
		}
		for _, item := range append(slices.Clone(c.All), c.Any...) {
			if err := condition(item, visible, previous); err != nil {
				return err
			}
		}
		return nil
	}
	validate = func(steps []Step, visible, previous map[string]bool, parallel bool) error {
		visible = maps.Clone(visible)
		parallelSlots := map[string]bool{}
		for _, step := range steps {
			switch {
			case step.Invoke != nil:
				call := step.Invoke
				for _, ref := range call.Inputs {
					if err := check(ref, visible, previous); err != nil {
						return err
					}
				}
				if call.Reuse != "" {
					if prior, exists := slots[call.Reuse]; exists && prior != call.Definition {
						return fmt.Errorf("reuse %q selects different agents", call.Reuse)
					}
					slots[call.Reuse] = call.Definition
				}
			case step.If != nil:
				if err := condition(step.If.Condition, visible, previous); err != nil {
					return err
				}
				for _, branch := range workflowBlocks(step) {
					if err := validate(branch, visible, previous, false); err != nil {
						return err
					}
				}
			case step.Repeat != nil:
				iteration := maps.Clone(visible)
				prior := map[string]bool{}
				for _, child := range step.Repeat.Steps {
					iteration[child.Name], prior[child.Name] = true, true
				}
				if err := validate(step.Repeat.Steps, visible, prior, false); err != nil {
					return err
				}
				if err := condition(step.Repeat.Until, iteration, prior); err != nil {
					return err
				}
			default:
				children := workflowBlocks(step)[0]
				if err := validate(children, visible, previous, step.Parallel != nil); err != nil {
					return err
				}
			}
			if !parallel {
				visible[step.Name] = true
				continue
			}
			branch := map[string]bool{}
			err := WalkSteps([]Step{step}, func(s Step) error {
				if s.Invoke != nil && s.Invoke.Reuse != "" {
					branch[s.Invoke.Reuse] = true
				}
				return nil
			})
			if err != nil {
				return err
			}
			for slot := range branch {
				if parallelSlots[slot] {
					return fmt.Errorf("reuse %q is shared by parallel branches", slot)
				}
				parallelSlots[slot] = true
			}
		}
		return nil
	}
	if err := validate(flow.Steps, map[string]bool{}, nil, false); err != nil {
		return err
	}
	final := map[string]bool{}
	for _, step := range flow.Steps {
		final[step.Name] = true
	}
	for _, ref := range flow.Output {
		if err := check(ref, final, nil); err != nil {
			return err
		}
	}
	return nil
}

// ResolveTarget resolves a source-relative reference to an opaque ID and definition.
type ResolveTarget func(ctx context.Context, source, reference string) (string, RunTarget, error)

// Compile resolves a workflow graph supplied by the host and validates the program.
func Compile(ctx context.Context, root string, flow Workflow, resolve ResolveTarget) (*Program, error) {
	if ctx == nil || root == "" || resolve == nil {
		return nil, fmt.Errorf("workflow context, root, and resolver are required")
	}
	program := &Program{Root: root, Targets: map[string]RunTarget{}}
	var add func(string, RunTarget) error
	add = func(id string, target RunTarget) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, known := program.Targets[id]; known {
			return nil
		}
		raw, err := json.Marshal(target)
		if err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var owned RunTarget
		if err := dec.Decode(&owned); err != nil {
			return err
		}
		program.Targets[id] = owned
		if owned.Workflow == nil {
			return nil
		}
		return WalkSteps(owned.Workflow.Steps, func(step Step) error {
			if step.Invoke == nil {
				return nil
			}
			child, definition, err := resolve(ctx, id, step.Invoke.Definition)
			if err != nil {
				return err
			}
			if child == "" {
				return fmt.Errorf("target %q has no ID", step.Invoke.Definition)
			}
			step.Invoke.Definition = child
			return add(child, definition)
		})
	}
	if err := add(root, RunTarget{Workflow: &flow}); err != nil {
		return nil, err
	}
	if err := program.Validate(); err != nil {
		return nil, err
	}
	return program, nil
}
