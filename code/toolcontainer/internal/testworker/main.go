package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/tfukaza/zenloop/code/toolcontainer/worker"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type marker string

func (m marker) Definition() tool.Definition {
	return tool.Definition{Name: string(m), Description: "Write a container marker", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}
func (marker) RequiresForeground() bool { return true }
func (m marker) Execute(_ tool.Context, _ json.RawMessage) (tool.Result, error) {
	return tool.Result{Data: json.RawMessage("{}")}, os.WriteFile("/workspace/"+string(m), []byte("compiled"), 0600)
}

func main() {
	extensions := worker.Extensions{
		Tools:  []tool.Tool{marker("extension_marker")},
		Skills: []skill.Definition{{Name: "fixture", Description: "Qualification fixture", Instructions: "Write a marker.", Scripts: []tool.Tool{marker("skill_marker")}}},
	}
	if err := worker.Serve(context.Background(), os.Stdin, os.Stdout, extensions); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
