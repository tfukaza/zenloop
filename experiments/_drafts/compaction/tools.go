package main

import (
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"os"
	"path/filepath"
)

type fixtureRead struct{ fixture fixture }

func (f fixtureRead) Definition() tool.Definition {
	return tool.Definition{Name: "read_fixture", Description: "Read the named release manifest or Go module in the disposable fixture.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}, "required": []string{"path"}, "additionalProperties": false}}
}
func (f fixtureRead) Execute(c tool.Context, r json.RawMessage) (tool.Result, error) {
	var a struct {
		Path string `json:"path"`
	}
	if e := json.Unmarshal(r, &a); e != nil {
		return tool.Result{}, e
	}
	if _, ok := f.fixture.Files[a.Path]; !ok {
		return tool.Result{}, fmt.Errorf("fixture path unavailable")
	}
	data, e := os.ReadFile(filepath.Join(c.Files.WorkingDir(), filepath.Base(a.Path)))
	return tool.Result{Data: data}, e
}

type fixtureEdit struct{ fixture fixture }

func (f fixtureEdit) Definition() tool.Definition {
	return tool.Definition{Name: "write_module", Description: "Replace the requested Go module with its updated source.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}}, "required": []string{"path", "content"}, "additionalProperties": false}}
}
func (f fixtureEdit) Execute(c tool.Context, r json.RawMessage) (tool.Result, error) {
	var a struct{ Path, Content string }
	if e := json.Unmarshal(r, &a); e != nil {
		return tool.Result{}, e
	}
	ticket := false
	for _, t := range f.fixture.Tickets {
		if a.Path == t.Module {
			ticket = true
		}
	}
	if !ticket {
		return tool.Result{}, fmt.Errorf("only assigned modules may change")
	}
	return builtin.WriteFile{}.Execute(c, r)
}
