// Package sandbox runs Python and shell tools using explicitly configured
// isolation backends. Exposed Go tools remain trusted host code and own credentials.
package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

// Config is immutable host policy. Exposed tools run in the ZenLoop process,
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
		case shellToolName, codeToolName, "spawn_agent":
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

const (
	codeToolName        = "execute_code"
	codeToolDescription = "Execute Python 3 in a fresh isolated execution environment. Only mounted working-directory files persist inside the script environment. Exposed host tools use ZenLoop process permissions, including paths outside that directory. Import tools and ToolError from zenloop_tools. tools.call(name, arguments) returns a dictionary or raises ToolError with partial .data; use threads for independent calls. tools.list() returns the catalog; tools.describe(name) returns one definition. No direct network access. Use tools.list() for the input/output schemas of permitted tools. Callable host tool summaries: "
)

type codeTool struct{ executor *Executor }

// codeInput bounds code to the 1 MiB source limit that runSource enforces in bytes.
type codeInput struct {
	Code string `json:"code" schema:"minLength=1,maxLength=1048576"`
}

func (t codeTool) Run(ctx tool.Context, input codeInput) (tool.Result, error) {
	return t.executor.runSource(ctx, wire.ModePython, input.Code)
}

func (t codeTool) Describe(ctx tool.DescriptionContext) (string, error) {
	return t.executor.describe(ctx, codeToolDescription)
}

func (codeTool) ConfigureDefinition(d *tool.Definition) { d.OutputSchema = executionOutputSchema() }

const (
	shellToolName        = "bash"
	shellToolDescription = "Run bash --noprofile --norc -c in a fresh isolated execution environment with no network or host credentials. Only workspace files persist. "
)

type shellTool struct{ executor *Executor }

// shellInput bounds command to the 1 MiB source limit that runSource enforces in bytes.
type shellInput struct {
	Command string `json:"command" schema:"minLength=1,maxLength=1048576"`
}

func (t shellTool) Run(ctx tool.Context, input shellInput) (tool.Result, error) {
	return t.executor.runSource(ctx, wire.ModeShell, input.Command)
}

func (t shellTool) Describe(ctx tool.DescriptionContext) (string, error) {
	return t.executor.describe(ctx, shellToolDescription)
}

func (shellTool) ConfigureDefinition(d *tool.Definition) { d.OutputSchema = executionOutputSchema() }

// executionOutputSchema describes shell.ShellOutput, the data of every execution
// result. Run returns tool.Result to carry emitted images, so the generator cannot
// derive it. A failed derivation leaves the schema nil, which registration rejects.
func executionOutputSchema() map[string]any {
	schema, _ := tool.Schema[shell.ShellOutput]()
	return schema
}

// describe appends summaries of the host tools the invoking agent may call.
func (e *Executor) describe(ctx tool.DescriptionContext, description string) (string, error) {
	registry, err := e.permittedRegistry(ctx.AllowTool)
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

func (e *Executor) runSource(c tool.Context, mode wire.Mode, source string) (tool.Result, error) {
	if strings.TrimSpace(source) == "" || len(source) > 1<<20 {
		return tool.Result{}, fmt.Errorf("code or command must be nonempty and at most 1 MiB")
	}
	if c.Files == nil || c.Files.WorkingDir() == "" {
		return tool.Result{}, fmt.Errorf("sandbox requires a session working directory")
	}
	return e.run(c, mode, source)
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

func (e *Executor) run(c tool.Context, mode wire.Mode, source string) (data tool.Result, err error) {
	defer func() {
		if c.Err() != nil {
			err = errors.Join(c.Err(), err)
		}
	}()
	ctx, cancel := context.WithCancel(c.Context)
	defer cancel()
	if err = ctx.Err(); err != nil {
		return tool.Result{}, err
	}
	registry, err := e.permittedRegistry(c.AllowTool)
	if err != nil {
		return tool.Result{}, err
	}
	if c.ResolveTool != nil {
		tools := make([]tool.Tool, 0, len(registry.Names()))
		for _, name := range registry.Names() {
			t, _ := registry.Lookup(name)
			if bound, ok := c.ResolveTool(name); ok {
				t = bound
			}
			tools = append(tools, t)
		}
		registry, err = tool.NewRegistry(tools)
		if err != nil {
			return tool.Result{}, err
		}
	}
	catalog, err := registry.ResolveDefinitions(tool.DescriptionContext{Context: ctx, Agent: c.Agent, AllowTool: c.AllowTool})
	if err != nil {
		return tool.Result{}, err
	}
	process, err := e.backend.Start(ctx, c.Files.WorkingDir())
	if err != nil {
		return tool.Result{}, err
	}
	if process == nil {
		return tool.Result{}, fmt.Errorf("sandbox backend returned no process")
	}
	defer func() {
		cancel()
		cleanup, stop := context.WithTimeout(context.WithoutCancel(c.Context), 10*time.Second)
		defer stop()
		err = errors.Join(err, process.Close(cleanup))
	}()
	stdin, stdout := process.Stdin(), process.Stdout()
	if stdin == nil || stdout == nil {
		return tool.Result{}, fmt.Errorf("sandbox backend returned nil protocol streams")
	}
	closePipes := func() { _ = stdin.Close(); _ = stdout.Close() }
	stop := context.AfterFunc(ctx, closePipes)
	defer stop()
	defer closePipes()
	writer := &wire.Writer{W: stdin}
	if err = writer.Write(wire.Frame{Type: wire.FrameStart, Protocol: wire.ProtocolVersion, MaxPayloadBytes: e.maxPayloadBytes, Mode: mode, Source: source, Catalog: catalog}); err != nil {
		return tool.Result{}, fmt.Errorf("sandbox transport failed")
	}
	writer.Limit = wire.FrameLimit(e.maxPayloadBytes)
	return e.exchange(ctx, c, registry, stdout, writer)
}

func (e *Executor) exchange(parent context.Context, c tool.Context, registry *tool.Registry, input io.Reader, writer *wire.Writer) (tool.Result, error) {
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	closePipes := func() {
		if c, ok := input.(io.Closer); ok {
			_ = c.Close()
		}
		if c, ok := writer.W.(io.Closer); ok {
			_ = c.Close()
		}
	}
	stop := context.AfterFunc(ctx, closePipes)
	defer stop()
	defer closePipes()
	pending := make(chan struct{}, 4)
	var lastID uint64
	for {
		frame, err := wire.ReadLimit(input, wire.FrameLimit(e.maxPayloadBytes))
		if err != nil {
			if ctx.Err() != nil {
				return tool.Result{}, ctx.Err()
			}
			return tool.Result{}, fmt.Errorf("sandbox transport ended without a result")
		}
		switch frame.Type {
		case wire.FrameExit:
			if frame.Output == nil {
				return tool.Result{}, fmt.Errorf("invalid sandbox exit")
			}
			if len(frame.Output.Stdout) > wire.MaxOutput || len(frame.Output.Stderr) > wire.MaxOutput {
				return tool.Result{}, fmt.Errorf("sandbox output exceeds limit")
			}
			data, _ := json.Marshal(frame.Output)
			var parts []model.ContentPart
			if len(frame.Content) > 0 {
				parts = append([]model.ContentPart{{Text: string(data)}}, frame.Content...)
			}
			encodedContent, _ := json.Marshal(parts)
			if len(data)+len(encodedContent) > e.maxPayloadBytes {
				return tool.Result{Data: data}, fmt.Errorf("emitted result exceeds sandbox payload limit")
			}

			if frame.Error != nil {
				return tool.Result{Data: data, Content: parts}, fmt.Errorf("%s", frame.Error.Message)
			}
			return tool.Result{Data: data, Content: parts}, nil
		case wire.FrameCall:
			if frame.ID == 0 || frame.ID <= lastID || len(frame.Arguments) > e.maxPayloadBytes {
				return tool.Result{}, fmt.Errorf("invalid sandbox call")
			}
			lastID = frame.ID
			select {
			case pending <- struct{}{}:
			default:
				if writer.Write(wire.Frame{Type: wire.FrameResult, ID: frame.ID, Error: &model.ToolError{Message: "sandbox call capacity exceeded"}}) != nil {
					return tool.Result{}, fmt.Errorf("sandbox transport failed")
				}
				continue
			}
			workers.Go(func() {
				defer func() { <-pending }()
				response := wire.Frame{Type: wire.FrameResult, ID: frame.ID}
				select {
				case e.permits <- struct{}{}:
				case <-ctx.Done():
					return
				}
				defer func() { <-e.permits }()
				if ctx.Err() != nil {
					return
				}
				ids := c.IDs
				if ids == nil {
					ids = wordid.Local()
				}
				id, callErr := ids.Next(ctx, frame.Name)
				var result tool.Result
				if callErr == nil {
					call := model.NewToolCall(model.ToolCallInput{ID: id, Name: frame.Name, Arguments: frame.Arguments})
					if c.AllowTool != nil && !c.AllowTool(frame.Name) {
						callErr = fmt.Errorf("tool %q is not permitted", frame.Name)
					} else if c.InvokeTool != nil {
						result, callErr = c.InvokeTool(ctx, registry, call)
					} else {
						child := tool.Context{Context: ctx, CallID: id, Agent: c.Agent.Clone(), Files: c.Files, Resources: c.Resources, IDs: ids, AllowTool: c.AllowTool}
						result, callErr = registry.Invoke(child, call)
					}
				}
				encodedResult, encodeErr := json.Marshal(result)
				contentBytes := 0
				if result.Content != nil {
					encodedContent, _ := json.Marshal(result.Content)
					contentBytes = len(encodedContent)
				}
				if encodeErr != nil || len(result.Data)+contentBytes > e.maxPayloadBytes || len(encodedResult) > e.maxPayloadBytes+64 {
					result = tool.Result{}
					callErr = fmt.Errorf("tool result exceeds sandbox limit")
				}
				response.Data = result.Data
				response.Content = result.Content
				if callErr != nil {
					response.Error = &model.ToolError{Message: callErr.Error()}
				}
				if writer.Write(response) != nil {
					cancel()
				}
			})
		default:
			return tool.Result{}, fmt.Errorf("invalid sandbox message")
		}
	}
}

// Backend launches fresh isolated runners speaking the protocol documented in
// docs/public/code/03-reference/03-tools/03-command-sandboxing.md. Implementations
// are trusted enforcement code: they must separate host credentials, restrict
// filesystem and network access, and reliably stop invocation descendants.
// Resource controls are backend-specific. Backends must support concurrent Start
// calls and own immutable configuration.
type Backend interface {
	// Start sets the runner's working directory to its view of workspace and returns
	// protocol-only streams. Cancellation must interrupt startup. On error Start
	// returns no process and cleans up partial resources, even after cancellation.
	Start(ctx context.Context, workspace string) (Process, error)
}

// Process owns one runner and all resources started by Backend.Start. Its nonnil
// streams must support concurrent Close and blocked I/O; closing them unblocks I/O.
// Canceling the Start context must stop execution. The executor closes streams
// on exit or cancellation, then calls Close after joining trusted host calls.
type Process interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	// Close starts cleanup and waits up to ctx's deadline. Successful cleanup stops
	// descendants, joins owned work, and releases resources. It is idempotent;
	// after a wait timeout cleanup remains owned and bounded. Errors must identify
	// resources requiring recovery without exposing host secrets.
	Close(ctx context.Context) error
}

//go:generate go run github.com/tfukaza/zenloop/sdk/cmd/zenloop-toolgen .
