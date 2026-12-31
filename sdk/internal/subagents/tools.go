package subagents

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/tool"
)

//go:generate go run github.com/tfukaza/zenloop/sdk/cmd/zenloop-toolgen .

const (
	SpawnName            = "spawn_agent"
	ForkName             = "fork_agent"
	spawnToolName        = SpawnName
	spawnToolDescription = "Start a declared subagent asynchronously."
)

// Definition describes a child available to the model.
type Definition struct{ Name, Description string }

type spawnTool struct {
	children []Definition
	launch   func(name, instruction string) (string, error)
}

type spawnInput struct {
	Name        string `json:"name"`
	Instruction string `json:"instruction"`
}

type spawnOutput struct {
	AgentID string `json:"agent_id"`
}

// SpawnTool offers the allowed child definitions and submits the model's selection.
func SpawnTool(children []Definition, launch func(name, instruction string) (string, error)) tool.Tool {
	return spawnTool{children: children, launch: launch}
}

func (t spawnTool) Run(_ tool.Context, input spawnInput) (*spawnOutput, error) {
	id, err := t.launch(input.Name, input.Instruction)
	if err != nil {
		return nil, err
	}
	return &spawnOutput{AgentID: id}, nil
}

func (t spawnTool) ConfigureDefinition(d *tool.Definition) {
	names := make([]any, 0, len(t.children))
	description := "Start a declared subagent asynchronously. Returns the child agent ID. Its final answer is delivered automatically. Available agents:"
	for _, child := range t.children {
		names = append(names, child.Name)
		description += "\n" + child.Name + ": " + child.Description
	}
	*d = tool.Definition{
		Name: spawnToolName, Description: description,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":        map[string]any{"type": "string", "enum": names},
				"instruction": map[string]any{"type": "string"},
			},
			"required": []string{"name", "instruction"}, "additionalProperties": false,
		},
		OutputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"agent_id": map[string]any{"type": "string"},
			},
			"required": []string{"agent_id"}, "additionalProperties": false,
		},
	}
}

// ForkDefinition advertises the contract for a self-fork.
func ForkDefinition() tool.Definition {
	return tool.Definition{
		Name: ForkName, Description: "Start a child with a copy of the conversation through the last complete tool boundary.",
		Parameters:   map[string]any{"type": "object", "properties": map[string]any{"instruction": map[string]any{"type": "string"}}, "required": []string{"instruction"}, "additionalProperties": false},
		OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"agent_id": map[string]any{"type": "string"}}, "required": []string{"agent_id"}},
	}
}

// ExecuteFork decodes an assignment and submits it to the invoking agent.
func ExecuteFork(ctx tool.Context, raw json.RawMessage, launch func(string) (string, error)) (tool.Result, error) {
	var input struct {
		Instruction string `json:"instruction"`
	}
	if err := tool.DecodeArguments(raw, &input); err != nil {
		return tool.Result{}, err
	}
	if strings.TrimSpace(input.Instruction) == "" {
		return tool.Result{}, fmt.Errorf("fork instruction is required")
	}
	if launch == nil || ctx.CallID == "" {
		return tool.Result{}, fmt.Errorf("fork tool requires an agent")
	}
	id, err := launch(input.Instruction)
	if err != nil {
		return tool.Result{}, err
	}
	data, err := json.Marshal(spawnOutput{AgentID: id})
	return tool.Result{Data: data}, err
}
