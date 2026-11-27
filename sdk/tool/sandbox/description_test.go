package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type catalogModel string

func (m catalogModel) ModelID() string { return string(m) }
func (catalogModel) Generate(context.Context, model.Request) (model.Response, error) {
	panic("unexpected generation")
}

func TestSandboxCatalogUsesInvokingModel(t *testing.T) {
	failure := errors.New("catalog failed")
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			starts := 0
			var process *pipeProcess
			e, err := New(Config{Backend: backendFunc(func(context.Context, string) (Process, error) {
				starts++
				process = newPipeProcess(t, func(input io.ReadCloser, output io.Writer) error {
					frame, err := wire.Read(input)
					if err != nil {
						return err
					}
					if len(frame.Catalog) != 1 || frame.Catalog[0].Description() != "current-model" {
						return fmt.Errorf("wrong catalog: %+v", frame.Catalog)
					}
					return (&wire.Writer{W: output}).Write(wire.Frame{Type: "exit", Output: &builtin.ShellOutput{Stdout: "ok"}})
				})
				return process, nil
			}), Tools: []tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "dynamic", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema(), DescriptionCallback: func(c tool.DescriptionContext) (string, error) {
				if fail {
					return "", failure
				}
				return c.Agent.Parameters.Model.ModelID(), nil
			}}}}})
			if err != nil {
				t.Fatal(err)
			}
			files, err := workspace.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = files.Close() })
			c := tool.Context{Context: ctx, Files: files, Agent: &agentctx.Agent{Parameters: agentctx.AgentParameters{Model: catalogModel("current-model")}}}
			if !fail {
				r, err := tool.NewRegistry([]tool.Tool{e.CodeTool()})
				if err != nil {
					t.Fatal(err)
				}
				defs, err := r.ResolveDefinitions(tool.DescriptionContext{Context: c, Agent: c.Agent})
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(defs[0].Description(), `"description":"current-model"`) {
					t.Fatalf("model description: %v", defs[0].Description())
				}
			}
			_, err = e.CodeTool().Execute(c, []byte(`{"code":"pass"}`))
			if fail {
				if !errors.Is(err, failure) || starts != 0 {
					t.Fatalf("failed catalog started backend: %d %v", starts, err)
				}
			} else if err != nil || starts != 1 || process.closed.Load() != 1 {
				t.Fatalf("execution/cleanup: starts=%d err=%v", starts, err)
			}
		})
	}
}
