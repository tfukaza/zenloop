package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
	"github.com/tfukaza/zenloop/sdk/workspace"
	"io"
	"strings"
	"testing"
)

type contentFixture struct{ text string }

func (contentFixture) Definition() tool.Definition {
	return tool.Definition{Name: "content", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}
func (t contentFixture) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{Data: json.RawMessage(`{"value":7}`), Content: []model.ContentPart{{Text: t.text}}}, nil
}
func TestContentSizeLimitIsRecoverableInsideBridge(t *testing.T) {
	backend := backendFunc(func(context.Context, string) (Process, error) {
		return newPipeProcess(t, func(input io.ReadCloser, output io.Writer) error {
			if _, err := wire.Read(input); err != nil {
				return err
			}
			writer := &wire.Writer{W: output}
			for i, name := range []string{"large", "small"} {
				if err := writer.Write(wire.Frame{Type: "call", ID: uint64(i + 1), Name: name, Arguments: json.RawMessage(`{}`)}); err != nil {
					return err
				}
				result, err := wire.Read(input)
				if err != nil {
					return err
				}
				if name == "large" {
					if result.Error == nil || !strings.Contains(result.Error.Message, "exceeds") {
						return fmt.Errorf("oversized content did not return a recoverable error: error=%v content_parts=%d", result.Error, len(result.Content))
					}
				} else if result.Error != nil || len(result.Content) != 1 || result.Content[0].Text != "small" || string(result.Data) != `{"value":7}` {
					return errors.New("subsequent call or content lost")
				}
			}
			return writer.Write(wire.Frame{Type: "exit", Output: &builtin.ShellOutput{ExitCode: 0}})
		}), nil
	})
	large, _ := tool.Rebind(renameContent("large"), contentFixture{text: strings.Repeat("x", wire.MaxPayload+1)})
	small, _ := tool.Rebind(renameContent("small"), contentFixture{text: "small"})
	executor, err := New(Config{Backend: backend, Tools: []tool.Tool{large, small}})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if _, err = executor.CodeTool().Execute(tool.Context{Context: t.Context(), Files: files}, json.RawMessage(`{"code":"script"}`)); err != nil {
		t.Fatal(err)
	}
}

type renameContent string

func (t renameContent) Definition() tool.Definition {
	d := contentFixture{}.Definition()
	d.Name = string(t)
	return d
}
func (renameContent) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{}, errors.New("unbound fixture")
}
