// Package sandbox runs Python and shell tools using explicitly configured
// isolation backends. Exposed Go tools remain trusted host code and own credentials.
package sandbox

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/tool"
)

// Config is immutable host policy. Exposed tools run in the Zenloop process,
// with its filesystem permissions; script isolation does not restrict host calls.
// Backend is required; zero MaxConcurrentToolCalls selects four host calls.
// The backend remains host-owned and must not change policy during execution.
type Config struct {
	// MaxPayloadBytes bounds arguments and serialized result content; zero selects 1 MiB.
	MaxPayloadBytes        int
	Backend                Backend
	Tools                  []tool.Tool
	MaxConcurrentToolCalls int
}

// Executor shares frozen capabilities and bridge permits across all its tools.
// Reuse the same executor across agents and harness reloads. It holds no live
// executions between calls and requires no Close operation.
type Executor struct {
	maxPayloadBytes int
	backend         Backend
	registry        *tool.Registry
	permits         chan struct{}
}

// New snapshots host policy without starting processes or contacting a backend.
// There is no default backend: callers must configure isolation explicitly.
func New(c Config) (*Executor, error) {
	if c.MaxPayloadBytes == 0 {
		c.MaxPayloadBytes = 1 << 20
	}
	if c.MaxPayloadBytes < 1 || c.MaxPayloadBytes > (1<<31)-1-(64<<10) {
		return nil, fmt.Errorf("invalid sandbox payload limit")
	}
	if c.Backend == nil {
		return nil, fmt.Errorf("sandbox backend is required")
	}
	if c.MaxConcurrentToolCalls == 0 {
		c.MaxConcurrentToolCalls = 4
	}
	if c.MaxConcurrentToolCalls < 1 {
		return nil, fmt.Errorf("sandbox host-call limit must be positive")
	}
	for _, t := range c.Tools {
		if t == nil {
			return nil, fmt.Errorf("nil sandbox tool")
		}
		name := t.Definition().Name
		switch name {
		case "bash", "execute_code", "spawn_agent":
			return nil, fmt.Errorf("tool %q cannot be exposed to scripts", name)
		}

	}
	r, err := tool.NewRegistry(c.Tools)
	if err != nil {
		return nil, err
	}
	return &Executor{maxPayloadBytes: c.MaxPayloadBytes, backend: c.Backend, registry: r, permits: make(chan struct{}, c.MaxConcurrentToolCalls)}, nil
}

// CodeTool returns the Python execute_code capability.
func (e *Executor) CodeTool() tool.Tool { return codeTool{executor: e} }

// ShellTool returns a shell capability confined to this executor's policy.
func (e *Executor) ShellTool() tool.Tool { return shellTool{executor: e} }

type executionTool struct {
	executor *Executor
	mode     string
}

func (t executionTool) ConfigureDefinition(d *tool.Definition) {
	name, field := "execute_code", "code"
	description := "Execute Python 3 in a fresh isolated execution environment. Only mounted working-directory files persist inside the script environment. Exposed host tools use Zenloop process permissions, including paths outside that directory. Import tools and ToolError from zenloop_tools. tools.call(name, arguments) returns a dictionary or raises ToolError with partial .data; use threads for independent calls. tools.list() returns the catalog; tools.describe(name) returns one definition. No direct network access. Use tools.list() for the input/output schemas of permitted tools. Callable host tool summaries: "
	if t.mode == "shell" {
		name, field = "bash", "command"
		description = "Run bash --noprofile --norc -c in a fresh isolated execution environment with no network or host credentials. Only workspace files persist. "
	}
	callback := func(ctx tool.DescriptionContext) (string, error) {
		registry, err := t.executor.permittedRegistry(ctx.AllowTool)
		if err != nil {
			return "", err
		}
		definitions, err := registry.ResolveDefinitions(ctx)
		if err != nil {
			return "", err
		}
		type summary struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		entries := make([]summary, 0, len(definitions))
		for _, d := range definitions {
			entries = append(entries, summary{Name: d.Name(), Description: d.Description()})
		}
		catalog, err := json.Marshal(entries)
		if err != nil {
			return "", err
		}
		return description + string(catalog), nil
	}
	schema := map[string]any{"additionalProperties": false, "properties": map[string]any{"exit_code": map[string]any{"maximum": 9223372036854775807, "minimum": -9223372036854775808, "type": "integer"}, "stderr": map[string]any{"type": "string"}, "stderr_truncated": map[string]any{"type": "boolean"}, "stdout": map[string]any{"type": "string"}, "stdout_truncated": map[string]any{"type": "boolean"}}, "required": []any{"stdout", "stderr", "exit_code", "stdout_truncated", "stderr_truncated"}, "type": "object"}
	*d = tool.Definition{Name: name, Description: description, DescriptionCallback: callback, Parameters: map[string]any{"type": "object", "properties": map[string]any{field: map[string]any{"type": "string", "minLength": 1, "maxLength": 1 << 20}}, "required": []string{field}, "additionalProperties": false}, OutputSchema: schema}
}
func (t executionTool) runSource(c tool.Context, source string) (tool.Result, error) {
	if strings.TrimSpace(source) == "" || len(source) > 1<<20 {
		return tool.Result{}, fmt.Errorf("code or command must be nonempty and at most 1 MiB")
	}
	if c.Files == nil || c.Files.WorkingDir() == "" {
		return tool.Result{}, fmt.Errorf("sandbox requires a session working directory")
	}
	return t.executor.run(c, t.mode, source)
}

const (
	codeToolName        = "execute_code"
	codeToolDescription = "Execute Python using its configured sandbox executor."
)

type codeTool struct{ executor *Executor }

type codeInput struct {
	Code string `json:"code"`
}

func (t codeTool) Run(ctx tool.Context, input codeInput) (tool.Result, error) {
	return (executionTool{executor: t.executor, mode: "python"}).runSource(ctx, input.Code)
}

func (t codeTool) ConfigureDefinition(d *tool.Definition) {
	executionTool{executor: t.executor, mode: "python"}.ConfigureDefinition(d)
}

const (
	shellToolName        = "bash"
	shellToolDescription = "Execute Bash using its configured sandbox executor."
)

type shellTool struct{ executor *Executor }

type shellInput struct {
	Command string `json:"command"`
}

func (t shellTool) Run(ctx tool.Context, input shellInput) (tool.Result, error) {
	return (executionTool{executor: t.executor, mode: "shell"}).runSource(ctx, input.Command)
}

func (t shellTool) ConfigureDefinition(d *tool.Definition) {
	executionTool{executor: t.executor, mode: "shell"}.ConfigureDefinition(d)
}

func (e *Executor) permittedRegistry(allow func(string) bool) (*tool.Registry, error) {
	if allow == nil {
		return e.registry, nil
	}
	var selected []tool.Tool
	for _, name := range e.registry.Names() {
		if allow(name) {
			t, _ := e.registry.Lookup(name)
			selected = append(selected, t)
		}
	}
	return tool.NewRegistry(selected)
}

// WithTools returns an executor with additional tools, sharing backend and call permits.
// Duplicate names fail; the original executor remains unchanged.
func (e *Executor) WithTools(tools []tool.Tool) (*Executor, error) {
	all := make([]tool.Tool, 0, len(e.registry.Names())+len(tools))
	for _, n := range e.registry.Names() {
		t, _ := e.registry.Lookup(n)
		all = append(all, t)
	}
	all = append(all, slices.Clone(tools)...)
	next, err := New(Config{Backend: e.backend, Tools: all, MaxPayloadBytes: e.maxPayloadBytes, MaxConcurrentToolCalls: cap(e.permits)})
	if err != nil {
		return nil, err
	}
	next.permits = e.permits
	return next, nil
}
