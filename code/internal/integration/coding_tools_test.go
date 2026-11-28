package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestCodingToolsReadEditSearch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package sample\nvar old = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	step := 0
	m := scriptedModel(func(_ context.Context, r model.Request) (model.Response, error) {
		step++
		if step == 1 {
			names := make([]string, r.Tools().Len())
			for i, d := range r.Tools().All() {
				names[i] = d.Name()
			}
			sort.Strings(names)
			if !reflect.DeepEqual(names, []string{"bash", "edit", "glob", "read", "search", "write"}) {
				return model.Response{}, fmt.Errorf("default roster: %v", names)
			}
		}
		request := func(name string, input any) model.Response {
			raw, _ := json.Marshal(input)
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: fmt.Sprint(step), Name: name, Arguments: raw})}}), StopReason: model.ToolCalls}
		}
		var data json.RawMessage
		if step > 1 {
			results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
			if results.Len() != 1 || results.At(0).HasError() {
				return model.Response{}, fmt.Errorf("tool results: %+v", results)
			}
			data = json.RawMessage(results.At(0).Data().String())
		}
		switch step {
		case 1:
			return request("read", map[string]any{"path": "main.go", "start_line": 2, "end_line": 2}), nil
		case 2:
			var out struct{ Text string }
			if err := json.Unmarshal(data, &out); err != nil {
				return model.Response{}, err
			}
			if out.Text != "2: var old = 1\n" {
				return model.Response{}, fmt.Errorf("read: %s", data)
			}
			return request("edit", map[string]any{"path": "main.go", "old_string": "var old = 1", "new_string": "var updated = 2"}), nil
		case 3:
			return request("search", map[string]any{"pattern": "updated", "glob": "**/*.go"}), nil
		case 4:
			var out struct {
				Matches []struct {
					Path string
					Line int
					Text string
				}
			}
			if err := json.Unmarshal(data, &out); err != nil {
				return model.Response{}, err
			}
			if len(out.Matches) != 1 || out.Matches[0].Path != "main.go" || out.Matches[0].Line != 2 || out.Matches[0].Text != "var updated = 2" {
				return model.Response{}, fmt.Errorf("search: %s", data)
			}
			return request("glob", map[string]any{"pattern": "**/*.go"}), nil
		case 5:
			var out struct{ Paths []string }
			if err := json.Unmarshal(data, &out); err != nil {
				return model.Response{}, err
			}
			if !reflect.DeepEqual(out.Paths, []string{"main.go"}) {
				return model.Response{}, fmt.Errorf("glob: %s", data)
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
		default:
			return model.Response{}, fmt.Errorf("unexpected request %d", step)
		}
	})
	disabled := false
	loaded, err := codeyaml.LoadSession(ctx, codeyaml.SessionConfig{WorkingDir: dir, Model: m, RootOverrides: agentrecipe.AgentConfigUpdate{Compaction: agentrecipe.CompactionOverrides{Enabled: &disabled}}})
	if err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewSession(ctx, loaded.Root, loaded.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	err = session.Start("update the variable")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if step != 5 {
		t.Fatalf("requests=%d", step)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "main.go")); err != nil || string(got) != "package sample\nvar updated = 2\n" {
		t.Fatalf("file=%q err=%v", got, err)
	}
}
