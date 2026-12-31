package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/workspace"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

// readableThroughTools runs one task whose model probes every path with a tool
// that opens it through the invocation's file view. It reports, per path,
// whether the open succeeded; any failure other than "missing" fails the test.
func readableThroughTools(t *testing.T, cfg sdk.SessionConfig, agent sdk.Agent, paths ...string) map[string]bool {
	t.Helper()
	cfg.WorkingDir = t.TempDir()
	for _, path := range paths {
		if err := os.WriteFile(filepath.Join(cfg.WorkingDir, path), []byte(path), 0600); err != nil {
			t.Fatal(err)
		}
	}
	probe := tooltest.Fixture{
		Spec: tool.Definition{
			Name:         "probe",
			Parameters:   map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}, "required": []string{"path"}},
			OutputSchema: tool.TextSchema(),
		},
		Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
			var input struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal(args, &input); err != nil {
				return nil, err
			}
			file, err := c.Files.OpenRead(input.Path)
			if errors.Is(err, fs.ErrNotExist) {
				return json.RawMessage(`{"text":"missing"}`), nil
			}
			if err != nil {
				return nil, err
			}
			return json.RawMessage(`{"text":"readable"}`), file.Close()
		},
	}
	calls := 0
	agent.Tools = []tool.Tool{probe}
	agent.Parameters = agentctx.AgentParameters{Model: testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		last := r.Messages().At(r.Messages().Len() - 1)
		switch {
		case calls == 1 && last.Role() == model.User:
			probes := make([]model.ToolCall, len(paths))
			for i, path := range paths {
				args, err := json.Marshal(map[string]string{"path": path})
				if err != nil {
					return model.Response{}, err
				}
				probes[i] = model.NewToolCall(model.ToolCallInput{ID: fmt.Sprintf("probe-%d", i), Name: "probe", Arguments: args})
			}
			return testkit.Batch(probes...), nil
		case calls == 2 && last.ToolResults().Len() == len(paths):
			return testkit.Completion("probed"), nil
		default:
			return model.Response{}, fmt.Errorf("unexpected model call %d after a %s message", calls, last.Role())
		}
	})}
	s, err := sdk.NewSession(t.Context(), &agent, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if _, err := testkit.Run(s, t.Context(), "probe"); err != nil {
		t.Fatal(err)
	}
	readable := make(map[string]bool, len(paths))
	for _, message := range s.History().All() {
		for i, result := range message.ToolResults().All() {
			if result.HasError() {
				t.Fatalf("probe %q failed: %s", paths[i], result.Envelope())
			}
			var output struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal([]byte(result.Data().String()), &output); err != nil {
				t.Fatal(err)
			}
			readable[paths[i]] = output.Text == "readable"
		}
	}
	if len(readable) != len(paths) {
		t.Fatalf("probed %d of %d paths", len(readable), len(paths))
	}
	return readable
}

func TestToolsReadDefinitionSourcesButNotHostReservedPaths(t *testing.T) {
	got := readableThroughTools(t,
		sdk.SessionConfig{ManagedPaths: []workspace.Rule{{Path: "reserved.yaml"}}},
		sdk.Agent{SourcePath: "own.yaml", SourceTarget: "target.yaml", HostInputs: []string{"input.yaml"}},
		"plain.txt", "own.yaml", "target.yaml", "input.yaml", "reserved.yaml")
	want := map[string]bool{"plain.txt": true, "own.yaml": true, "target.yaml": true, "input.yaml": false, "reserved.yaml": false}
	for path, readable := range want {
		if got[path] != readable {
			t.Errorf("%s readable = %v, want %v", path, got[path], readable)
		}
	}
}

// A host reservation and a definition-source grant can name the same path. The
// reservation wins: project configuration and other host-only definition inputs
// stay with trusted loaders even when an agent is defined in them.
func TestHostReservationOutranksDefinitionSourceGrant(t *testing.T) {
	for _, test := range []struct {
		name   string
		config sdk.SessionConfig
		agent  sdk.Agent
	}{
		{"host input is the source", sdk.SessionConfig{}, sdk.Agent{SourcePath: "own.yaml", HostInputs: []string{"own.yaml"}}},
		{"host input is the source target", sdk.SessionConfig{}, sdk.Agent{SourcePath: "link.yaml", SourceTarget: "own.yaml", HostInputs: []string{"own.yaml"}}},
		{"session rule is the source", sdk.SessionConfig{ManagedPaths: []workspace.Rule{{Path: "own.yaml"}}}, sdk.Agent{SourcePath: "own.yaml"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := readableThroughTools(t, test.config, test.agent, "plain.txt", "own.yaml")
			if !got["plain.txt"] {
				t.Error("unmanaged file is not readable")
			}
			if got["own.yaml"] {
				t.Error("host-reserved path became readable through the definition-source grant")
			}
		})
	}
}
