package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/telemetry/jsontrace"
	"github.com/tfukaza/zenloop/sdk/telemetry/oteladapter"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"golang.org/x/term"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/cli/internal/banner"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
)

// The CLI uses harness binding unless an embedding caller supplies an override.
var resolveModel code.ResolveModelCallback
var compiledProviders = code.Providers

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type listFlag []string

func (r *listFlag) String() string { return strings.Join(*r, ",") }
func (r *listFlag) Set(value string) error {
	if (value == "" && len(*r) > 0) || (len(*r) > 0 && (*r)[0] == "") {
		return fmt.Errorf("an empty list value cannot be combined with other entries")
	}
	*r = append(*r, value)
	return nil
}

func (r listFlag) values() []string {
	if len(r) == 1 && r[0] == "" {
		return nil
	}
	return []string(r)
}

func providerNames() []string { return compiledProviders() }

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		if file, ok := stdin.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
			args = []string{"--help"}
		}
	}
	if len(args) > 0 {
		switch args[0] {
		case "serve":
			return runServe(ctx, args[1:], stdin, stdout, stderr)
		case "auth":
			return runAuth(ctx, args[1:], stdin, stdout, stderr)
		case "banner":
			return banner.Run(ctx, args[1:], stdin, stdout)
		case "providers":
			if len(args) != 1 {
				return fmt.Errorf("providers takes no arguments")
			}
			names := providerNames()
			if len(names) == 0 {
				_, err := fmt.Fprintln(stdout, "No providers compiled in.")
				return err
			}
			_, err := fmt.Fprintln(stdout, strings.Join(names, "\n"))
			return err
		}
		if args[0] != "help" && !strings.HasPrefix(args[0], "-") {
			return fmt.Errorf("unknown command %q; use zlc --help or zlc -p TEXT", args[0])
		}
	}
	flags := flag.NewFlagSet("zlc", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: zlc [-p TEXT] [options]\n       zlc serve --cwd PATH [--listen 127.0.0.1:0]\n       zlc providers\n       zlc auth <login PROVIDER [--stdin] | authorize PROVIDER | logout PROVIDER | status [--json]>\n       zlc banner [--interactive]\n\nHeadless coding agent. Reads a task from stdin when -p/--prompt is omitted.\nAll providers are enabled by default; vendor tags restrict the bundle.\n\nOptions:")
		flags.PrintDefaults()
	}

	sandboxMode := flags.String("sandbox", "", fmt.Sprintf("Isolate command tools (compiled backends: %s); off by default", sandboxBackendList()))
	sandboxImage := flags.String("sandbox-image", "", "Existing trusted image for a selected container adapter")
	var sandboxTools listFlag
	flags.Var(&sandboxTools, "sandbox-tool", "Expose read, write, edit, search, or glob to scripts; repeat; none by default")
	clientName := flags.String("client", "", "Root client (inferred if exactly one is configured)")
	modelID := flags.String("model", "", "Root model ID (overrides .zenloop/config.yaml)")
	prompt := flags.String("prompt", "", "User prompt; reads stdin when omitted")
	flags.StringVar(prompt, "p", "", "User prompt (alias for --prompt)")
	cwdFlag := flags.String("cwd", ".", "Session working directory; defaults to the process current directory")
	baseURL := flags.String("base-url", "", "Override the provider API root")
	transcriptDir := flags.String("transcript-dir", "", "Optional transcript directory")
	systemPrompt := flags.String("system-prompt", code.DefaultSystemPrompt, "System prompt")
	maxCalls := flags.Int("max-model-calls", 32, "Maximum model calls per task")
	concurrency := flags.Int("max-concurrent-tools", 4, "Maximum simultaneous tools per task")
	maxBackgroundTools := flags.Int("max-background-tools", 4, "Maximum active background tools in the session")
	maxSubagentTasks := flags.Int("max-subagent-tasks", 16, "Maximum active subagent tasks in the session")
	maxOutput := flags.Int("max-output-tokens", 4096, "Maximum model output tokens per response")
	modelTimeout := flags.Duration("model-timeout", 120*time.Second, "Timeout for each model request")
	toolTimeout := flags.Duration("tool-timeout", 60*time.Second, "Timeout for each tool call")
	jsonOutput := flags.Bool("json", false, "Emit final result and statistics as JSON")
	verbose := flags.Bool("verbose", false, "Log model and tool activity to stderr")
	var tools listFlag
	flags.Var(&tools, "tool", "Enable a built-in tool ("+strings.Join(code.ToolNames(), ", ")+"); repeat to replace configured tools; empty clears the list")
	if len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		flags.SetOutput(stdout)
		flags.Usage()
		return nil
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *maxBackgroundTools < 1 || *maxSubagentTasks < 1 {
		return fmt.Errorf("background tool and subagent task limits must be positive")
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	var overrides code.AgentConfigUpdate
	promptProvided := false
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "client":
			overrides.Model.Client = clientName
		case "model":
			overrides.Model.ID = modelID
		case "base-url":
		case "max-output-tokens":
			overrides.Model.MaxOutputTokens = maxOutput
		case "system-prompt":
			overrides.SystemPrompt = systemPrompt
		case "max-model-calls":
			overrides.Limits.MaxModelCalls = maxCalls
		case "max-concurrent-tools":
			overrides.Limits.MaxConcurrentTools = concurrency
		case "model-timeout":
			overrides.Limits.ModelTimeout = modelTimeout
		case "tool-timeout":
			overrides.Limits.ToolTimeout = toolTimeout
		case "tool":
			values := tools.values()
			overrides.Tools = &values
		case "prompt", "p":
			promptProvided = true
		}
	})
	names := providerNames()
	if len(names) == 0 {
		return fmt.Errorf("no providers enabled; build with a supported provider tag")
	}
	if !promptProvided {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		*prompt = string(data)
	}
	if strings.TrimSpace(*prompt) == "" {
		return fmt.Errorf("prompt cannot be empty")
	}
	var executor *sandbox.Executor
	var err error
	if *sandboxMode == "" && (*sandboxImage != "" || len(sandboxTools) > 0) {
		return fmt.Errorf("sandbox options require --sandbox BACKEND")
	}
	if *sandboxMode != "" {
		var exposed []tool.Tool
		for _, name := range sandboxTools.values() {
			switch name {
			case "read":
				exposed = append(exposed, builtin.ReadFile{})
			case "write":
				exposed = append(exposed, builtin.WriteFile{})
			case "edit":
				exposed = append(exposed, builtin.EditFile{})
			case "search":
				exposed = append(exposed, builtin.Search{})
			case "glob":
				exposed = append(exposed, builtin.Glob{})
			default:
				return fmt.Errorf("unsupported script tool %q", name)
			}
		}
		backend, backendErr := newSandboxBackend(*sandboxMode, *sandboxImage)
		if backendErr != nil {
			return backendErr
		}
		executor, err = sandbox.New(sandbox.Config{Backend: backend, Tools: exposed})
		if err != nil {
			return err
		}
	}
	var clientSet *model.ClientSet
	if *baseURL != "" {
		document, err := codeyaml.Load(ctx, *cwdFlag)
		if err != nil {
			return err
		}
		settings, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), document.Defaults, document.Root, overrides)
		if err != nil {
			return err
		}
		definitions := document.Clients
		if definitions == nil {
			definitions = code.DefaultClientDefinitions()
		}
		name := settings.Model.Client
		if name == "" && len(definitions) == 1 {
			for n := range definitions {
				name = n
			}
		}
		d, ok := definitions[name]
		if !ok {
			return fmt.Errorf("--base-url requires a selected client")
		}
		if d.Connection.Gateway != nil {
			return fmt.Errorf("gateway mode forbids base URL overrides")
		}
		d.BaseURL = *baseURL
		definitions[name] = d
		bindings, err := code.ConfigureClients(code.Bindings{}, definitions)
		if err != nil {
			return err
		}
		clientSet = bindings.Clients
	}
	processors := []tracing.Processor{jsontrace.NewProcessor(stderr, jsontrace.WithStarts(*verbose))}
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	logHandler := slog.Handler(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: level}))
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT") != "" {
		processor, err := oteladapter.NewProcessor(ctx, oteladapter.Config{ServiceName: "zenloop-code"})
		if err != nil {
			return err
		}
		processors = append(processors, processor)
		logHandler = slog.NewMultiHandler(logHandler, processor.LogHandler())
	}
	logger := slog.New(logHandler)
	traces, err := tracing.NewProvider(tracing.Config{Processors: processors, Logger: logger})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := traces.Shutdown(cleanup); err != nil {
			logger.Error("tracing shutdown failed")
		}
	}()
	mcpConfiguration, err := codeyaml.LoadMCPConfig(ctx, *cwdFlag)
	if err != nil {
		return err
	}
	mcpCatalog, closeMCP, err := openMCP(ctx, mcpConfiguration, *cwdFlag)
	if err != nil {
		return err
	}
	defer closeMCP()
	sessionConfig, err := codeyaml.LoadSession(ctx, codeyaml.SessionConfig{
		MCP:     mcpCatalog,
		Tracing: traces, Logger: logger, CompactionLogger: logger,
		Clients:       clientSet,
		Sandbox:       executor,
		WorkingDir:    *cwdFlag,
		TranscriptDir: *transcriptDir,
		RootOverrides: overrides,
		ResolveModel:  resolveModel,
		WorkLimits:    sdk.WorkLimits{MaxBackgroundTools: *maxBackgroundTools, MaxSubagentTasks: *maxSubagentTasks},
	})
	if err != nil {
		return err
	}

	session, err := sdk.NewSession(ctx, sessionConfig.Root, sessionConfig.Config)
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	err = session.Start(*prompt)
	if err != nil {
		return err
	}
	result, taskErr := session.Wait(ctx)
	if idleErr := session.WaitIdle(ctx); idleErr != nil && taskErr == nil {
		taskErr = idleErr
	}
	if ctx.Err() == nil {
		var aggregate sdk.TaskResult
		for _, task := range session.Tasks() {
			item, err := task.Wait(ctx)
			aggregate.Usage.Add(item.Usage)
			aggregate.ModelCalls += item.ModelCalls
			aggregate.ToolCalls += item.ToolCalls
			if task.AgentID() == session.ID() {
				aggregate.Text = item.Text
				aggregate.Output = item.Output
				aggregate.StopReason = item.StopReason
				if err != nil {
					taskErr = err
				}
			}
		}
		result = aggregate
	}
	if *jsonOutput {
		output := struct {
			sdk.TaskResult
			Error string `json:"error,omitempty"`
		}{TaskResult: result}
		if taskErr != nil {
			output.Error = taskErr.Error()
		}
		if err := json.NewEncoder(stdout).Encode(output); err != nil {
			return err
		}
	} else if result.Text != "" {
		if _, err := fmt.Fprintln(stdout, result.Text); err != nil {
			return err
		}
	}
	return taskErr
}
