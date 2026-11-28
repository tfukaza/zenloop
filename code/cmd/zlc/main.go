package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"golang.org/x/term"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/cmd/zlc/internal/banner"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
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
		var exit runExit
		if errors.As(err, &exit) {
			os.Exit(exit.code)
		}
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
		case "run":
			return runDefinition(ctx, args[1:], stdout, stderr)
		case "runs":
			return runHistory(ctx, args[1:], stdout, stderr)
		case "definitions":
			return runDefinitions(ctx, args[1:], stdout, stderr)
		case "sessions":
			return runSessions(args[1:], stdout, stderr)
		case "resume":
			return runResume(ctx, args[1:], stdout, stderr)
		case "settings":
			return runSettings(ctx, args[1:], stdout, stderr)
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
		fmt.Fprintln(flags.Output(), "Usage: zlc [-p TEXT] [options]\n       zlc serve --cwd PATH [--listen 127.0.0.1:0]\n       zlc definitions [--cwd PATH] [--json]\n       zlc run (--agent NAME | --team NAME | --workflow NAME | --file PATH) [-p TEXT] [--inputs JSON]\n       zlc runs <list|inspect|wait|cancel> [options] [ID]\n       zlc settings <inspect|reload> [options]\n       zlc sessions [--cwd PATH] [--json]\n       zlc resume --session ID -p TEXT [--cwd PATH] [--json]\n       zlc providers\n       zlc auth <login PROVIDER [--stdin] | authorize PROVIDER | logout PROVIDER | status [--json]>\n       zlc banner [--interactive]\n\nHeadless coding agent. Reads a task from stdin when -p/--prompt is omitted.\nAll providers are enabled by default; vendor tags restrict the bundle.\n\nOptions:")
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
	containerImage, connectorManifest := toolContainerFlags(flags)
	cwdFlag := flags.String("cwd", ".", "Session working directory; defaults to the process current directory")
	baseURL := flags.String("base-url", "", "Override the provider API root")
	transcriptDir := flags.String("transcript-dir", "", "Optional transcript directory")
	enableModelRuns := flags.Bool("enable-model-runs", false, "Approve the project startup model run grants")
	save := flags.Bool("save", false, "Save this session for later continuation")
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
	var overrides agentrecipe.AgentConfigUpdate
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
	if *containerImage != "" && (*sandboxMode != "" || *baseURL != "") {
		return fmt.Errorf("--tool-container requires YAML provider routes and cannot be combined with --sandbox")
	}
	placement, err := codeyaml.ApproveToolContainer(ctx, *cwdFlag, *containerImage, *connectorManifest)
	if err != nil {
		return err
	}
	var executor *sandbox.Executor
	if *sandboxMode == "" && (*sandboxImage != "" || len(sandboxTools) > 0) {
		return fmt.Errorf("sandbox options require --sandbox BACKEND")
	}
	if *save && *sandboxMode != "" {
		return fmt.Errorf("--save requires a restorable configuration; sandbox execution cannot currently be restored")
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
	var savedClients map[string]code.ClientDefinition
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
		if *save {
			savedClients = definitions
		} else {
			bindings, err := code.ConfigureClients(code.Bindings{}, definitions)
			if err != nil {
				return err
			}
			clientSet = bindings.Clients
		}
	}
	logger, traces, closeTracing, err := openRunTracing(ctx, *verbose, stderr)
	if err != nil {
		return err
	}
	defer closeTracing()
	config := codeyaml.SessionConfig{
		Tracing: traces, Logger: logger, CompactionLogger: logger,
		Clients:       clientSet,
		Sandbox:       executor,
		WorkingDir:    *cwdFlag,
		TranscriptDir: *transcriptDir,
		RootOverrides: overrides,
		ResolveModel:  resolveModel,
		WorkLimits:    sdk.WorkLimits{MaxBackgroundTools: *maxBackgroundTools, MaxSubagentTasks: *maxSubagentTasks},
	}
	options := codeyaml.OpenOptions{Clients: savedClients, ToolContainer: placement}
	if *save {
		return runSavedSession(ctx, config, options, *enableModelRuns, *prompt, *jsonOutput, stdout, stderr)
	}
	options.Clients = nil
	return runTransientSession(ctx, config, options, *enableModelRuns, *prompt, *jsonOutput, stdout, stderr)
}

func runTransientSession(ctx context.Context, cfg codeyaml.SessionConfig, options codeyaml.OpenOptions, enableModelRuns bool, prompt string, machine bool, stdout, stderr io.Writer) (resultErr error) {
	if options.ToolContainer != nil {
		closeBroker, err := bindLocalMessaging(ctx, &cfg)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, closeBroker()) }()
	}
	options.OpenMCP = openMCP
	dispatch, err := prepareModelRuns(ctx, &cfg, options, nil, enableModelRuns)
	if err != nil {
		return err
	}
	setup, _, closeResources, err := codeyaml.OpenSession(ctx, cfg, options)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, closeResources()) }()
	session, err := sdk.NewSession(ctx, setup.Root, setup.Config)
	if err != nil {
		return err
	}
	if dispatch != nil {
		defer func() { resultErr = errors.Join(resultErr, dispatch.JoinCaller(session)) }()
	}
	return executeDefinitionAssignment(ctx, session, setup.InitialChildren, "", prompt, machine, stdout, stderr)
}
