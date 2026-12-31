package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/brokerclient"
	"github.com/tfukaza/zenloop/code/client"
	"github.com/tfukaza/zenloop/code/cmd/zlc/internal/banner"
	"github.com/tfukaza/zenloop/code/internal/agentdirectory"
	"github.com/tfukaza/zenloop/code/internal/runs"
	"github.com/tfukaza/zenloop/code/internal/sessionstate"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"github.com/tfukaza/zenloop/code/server"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/tracing/jsontrace"
	"github.com/tfukaza/zenloop/sdk/tracing/oteladapter"
	"github.com/tfukaza/zenloop/sdk/workflow"
	"golang.org/x/term"
)

// Tests can override model binding to exercise the CLI without calling a provider.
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
	var systemPromptSections listFlag
	flags.Var(&systemPromptSections, "system-prompt-section", "Include a startup context section (identity, agents, channels, skills, mcp); repeat to replace configured sections; empty clears the list")
	maxCalls := flags.Int("max-model-calls", 32, "Maximum model calls per task")
	concurrency := flags.Int("max-concurrent-tools", 4, "Maximum simultaneous tools per task")
	maxBackgroundTools := flags.Int("max-background-tools", 4, "Maximum active background tools in the session")
	maxSubagents := flags.Int("max-subagents", 16, "Maximum retained subagents in the session")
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
	if *maxBackgroundTools < 1 || *maxSubagents < 1 {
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
		case "system-prompt-section":
			values := systemPromptSections.values()
			overrides.SystemPromptSections = &values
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
				exposed = append(exposed, filetools.ReadFile{})
			case "write":
				exposed = append(exposed, filetools.WriteFile{})
			case "edit":
				exposed = append(exposed, filetools.EditFile{})
			case "search":
				exposed = append(exposed, filetools.Search{})
			case "glob":
				exposed = append(exposed, filetools.Glob{})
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
		WorkLimits:    sdk.WorkLimits{MaxBackgroundTools: *maxBackgroundTools, MaxSubagents: *maxSubagents},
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

func runDefinitions(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("zlc definitions", flag.ContinueOnError)
	flags.SetOutput(stderr)
	project := flags.String("cwd", ".", "Project directory")
	machine := flags.Bool("json", false, "Emit definitions as JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected definitions arguments")
	}
	definitions, err := codeyaml.ListDefinitions(ctx, *project)
	if err != nil {
		return err
	}
	if *machine {
		return json.NewEncoder(stdout).Encode(definitions)
	}
	for _, definition := range definitions {
		if _, err := fmt.Fprintf(stdout, "%s\t%s\t%s\n", definition.Kind, definition.Name, definition.Path); err != nil {
			return err
		}
	}
	return nil
}

func bindLocalMessaging(ctx context.Context, config *codeyaml.SessionConfig) (func() error, error) {
	broker, err := agentdirectory.NewBroker(ctx)
	if err != nil {
		return nil, err
	}
	config.Messaging = broker
	config.Tools = agentdirectory.Tools(nil)
	return func() error { return broker.Close(context.Background()) }, nil
}

type runExit struct {
	code    int
	message string
}

func (e runExit) Error() string { return e.message }

func runDefinition(ctx context.Context, args []string, stdout, stderr io.Writer) (resultErr error) {
	flags := flag.NewFlagSet("zlc run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	containerImage, connectorManifest := toolContainerFlags(flags)
	enableModelRuns := flags.Bool("enable-model-runs", false, "Approve the project startup model run grants")
	project := flags.String("cwd", ".", "Standalone project directory")
	var request api.RunRequest
	flags.StringVar(&request.Agent, "agent", "", "Project agent name")
	flags.StringVar(&request.Team, "team", "", "Project team name")
	flags.StringVar(&request.Workflow, "workflow", "", "Project workflow name")
	flags.StringVar(&request.File, "file", "", "Definition file relative to the project")
	flags.StringVar(&request.Assignment, "p", "", "Assignment text")
	input := flags.String("inputs", "", "JSON object of named input values")
	machine := flags.Bool("json", false, "Emit one final JSON result")
	persist := flags.Bool("save", false, "Save a standalone run and its conversation")
	worker := flags.String("worker", "", "Loopback worker URL")
	key := flags.String("idempotency-key", "", "Submission key for the worker")
	detach := flags.Bool("detach", false, "Return after submitting to the worker")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected run arguments")
	}
	if *input != "" {
		decoder := json.NewDecoder(strings.NewReader(*input))
		decoder.UseNumber()
		if err := decoder.Decode(&request.Inputs); err != nil || request.Inputs == nil || decoder.Decode(new(any)) != io.EOF {
			return fmt.Errorf("inputs must be a JSON object")
		}
	}
	request, fingerprint, err := runs.Request(request)
	if err != nil {
		return err
	}
	if *worker != "" {
		if *key == "" || *persist || *enableModelRuns || *project != "." || *containerImage != "" {
			return fmt.Errorf("hosted runs require --idempotency-key and use the worker's project and storage")
		}
		c, err := workerClient(*worker)
		if err != nil {
			return err
		}
		defer c.Close()
		result, err := c.StartRun(ctx, *key, request)
		if err != nil {
			return err
		}
		if !*detach && !result.Status.Terminal() {
			result, err = c.WaitRun(ctx, result.ID)
			if ctx.Err() != nil {
				return runExit{130, ctx.Err().Error()}
			}
		}
		if err != nil {
			return err
		}
		return printRun(stdout, result, *machine, !*detach)
	}
	if *key != "" || *detach {
		return fmt.Errorf("--idempotency-key and --detach require --worker")
	}

	logger, traces, closeTracing, err := openRunTracing(ctx, false, stderr)
	if err != nil {
		return err
	}
	defer closeTracing()
	config := codeyaml.SessionConfig{WorkingDir: *project, ResolveModel: resolveModel, Tracing: traces, Logger: logger, CompactionLogger: logger}
	closeBroker, err := bindLocalMessaging(ctx, &config)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, closeBroker()) }()
	var store *sessionstate.Store
	if *persist {
		store, err = sessionstate.Open(*project)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, store.Close()) }()
	}
	placement, err := codeyaml.ApproveToolContainer(ctx, *project, *containerImage, *connectorManifest)
	if err != nil {
		return err
	}
	options := codeyaml.OpenOptions{OpenMCP: openMCP, ToolContainer: placement}
	dispatch, err := prepareModelRuns(ctx, &config, options, store, *enableModelRuns)
	if err != nil {
		return err
	}
	execution, err := runs.Open(ctx, config, options, store, request, "", fingerprint, nil)
	if err != nil {
		return err
	}
	defer func() {
		execution.Session.Cancel()
		if dispatch != nil {
			resultErr = errors.Join(resultErr, dispatch.JoinCaller(execution.Session))
		}
		resultErr = errors.Join(resultErr, execution.Session.Close(context.WithoutCancel(ctx)), execution.CloseResources())
	}()
	if dispatch != nil {
		execution.JoinClosedCaller = dispatch.JoinCaller
	}
	result, err := execution.Run(ctx)
	if err != nil {
		return err
	}
	if !*persist {
		result.SessionID = ""
	}
	return printRun(stdout, result, *machine, true)
}

func workerClient(worker string) (*client.Client, error) {
	return client.New(api.Ready{URL: worker, Version: api.Version}, os.Getenv("ZLC_WORKER_TOKEN"))
}

func printRun(out io.Writer, result api.Run, machine, outcome bool) error {
	var err error
	switch {
	case machine:
		err = json.NewEncoder(out).Encode(result)
	case result.Text != "":
		_, err = fmt.Fprintln(out, result.Text)
	case len(result.Output) != 0:
		_, err = fmt.Fprintln(out, string(result.Output))
	default:
		_, err = fmt.Fprintln(out, result.ID, result.Status)
	}
	if err != nil || !outcome {
		return err
	}
	switch result.Status {
	case api.RunUnsuccessful:
		return runExit{2, result.Error}
	case api.RunInterrupted, api.RunCanceled:
		return runExit{130, result.Error}
	case api.RunFailed:
		return runExit{1, result.Error}
	}
	return nil
}

func runHistory(ctx context.Context, args []string, stdout, stderr io.Writer) (resultErr error) {
	if len(args) == 0 {
		return fmt.Errorf("zlc runs requires list, inspect, wait, or cancel")
	}
	action := args[0]
	flags := flag.NewFlagSet("zlc runs "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	project := flags.String("cwd", ".", "Project directory for offline inspection")
	worker := flags.String("worker", "", "Loopback worker URL")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if (action == "list" && flags.NArg() != 0) || (action != "list" && flags.NArg() != 1) {
		return fmt.Errorf("supply a run ID to inspect, wait, or cancel")
	}
	id := flags.Arg(0)
	var result any
	var err error
	if *worker == "" {
		if action != "list" && action != "inspect" {
			return fmt.Errorf("%s requires --worker", action)
		}
		store, err := sessionstate.Open(*project)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, store.Close()) }()
		if action == "list" {
			result, err := runs.List(ctx, store, nil)
			if err != nil {
				return err
			}
			return json.NewEncoder(stdout).Encode(result)
		}
		saved, _, _, err := store.RecoverRun(ctx, id)
		if err != nil {
			return err
		}
		if saved.ID == "" {
			return fmt.Errorf("unknown run %s", id)
		}
		result = saved
	} else {
		c, err := workerClient(*worker)
		if err != nil {
			return err
		}
		defer c.Close()
		switch action {
		case "list":
			result, err = c.Runs(ctx)
		case "inspect":
			result, err = c.Run(ctx, id)
		case "wait":
			run, err := c.WaitRun(ctx, id)
			if ctx.Err() != nil {
				return runExit{130, ctx.Err().Error()}
			}
			if err != nil {
				return err
			}
			return printRun(stdout, run, true, true)
		case "cancel":
			result, err = c.CancelRun(ctx, id)
		default:
			return fmt.Errorf("unknown runs operation %q", action)
		}
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(result)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(result)
}

func prepareModelRuns(ctx context.Context, config *codeyaml.SessionConfig, options codeyaml.OpenOptions, store *sessionstate.Store, enabled bool) (*runs.ModelRuns, error) {
	config.RootedWorkspace = options.ToolContainer != nil
	if !enabled {
		return nil, nil
	}
	service, err := runs.NewModelRuns(ctx, *config, options, store, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	if store != nil {
		if err := service.RecoverSaved(ctx); err != nil {
			return nil, err
		}
	}
	config.ModelRuns = service.Tools()
	return service, nil
}

func runSessions(args []string, stdout, stderr io.Writer) (resultErr error) {
	flags := flag.NewFlagSet("zlc sessions", flag.ContinueOnError)
	flags.SetOutput(stderr)
	project := flags.String("cwd", ".", "Project directory")
	machine := flags.Bool("json", false, "Emit saved session IDs as JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected sessions arguments")
	}
	store, err := sessionstate.Open(*project)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, store.Close()) }()
	ids, err := store.IDs()
	if err != nil {
		return err
	}
	if *machine {
		type sessionSummary struct {
			ID string `json:"id"`
		}
		out := make([]sessionSummary, 0, len(ids))
		for _, id := range ids {
			out = append(out, sessionSummary{ID: id})
		}
		return json.NewEncoder(stdout).Encode(out)
	}
	for _, id := range ids {
		if _, err := fmt.Fprintln(stdout, id); err != nil {
			return err
		}
	}
	return nil
}

func runSavedSession(ctx context.Context, cfg codeyaml.SessionConfig, options codeyaml.OpenOptions, enableModelRuns bool, prompt string, machine bool, stdout, stderr io.Writer) (resultErr error) {
	store, err := sessionstate.Open(cfg.WorkingDir)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, store.Close()) }()
	if options.ToolContainer != nil {
		closeBroker, err := bindLocalMessaging(ctx, &cfg)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, closeBroker()) }()
	}
	options.Persist, options.OpenMCP = true, openMCP
	dispatch, err := prepareModelRuns(ctx, &cfg, options, store, enableModelRuns)
	if err != nil {
		return err
	}
	setup, recipe, closeResources, err := codeyaml.OpenSession(ctx, cfg, options)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, closeResources()) }()
	session, err := store.Create(ctx, recipe, setup)
	if err != nil {
		return err
	}
	if dispatch != nil {
		defer func() { resultErr = errors.Join(resultErr, dispatch.JoinCaller(session)) }()
	}
	return executeDefinitionAssignment(ctx, session, setup.InitialChildren, session.ID(), prompt, machine, stdout, stderr)
}

func runResume(ctx context.Context, args []string, stdout, stderr io.Writer) (resultErr error) {
	flags := flag.NewFlagSet("zlc resume", flag.ContinueOnError)
	enableModelRuns := flags.Bool("enable-model-runs", false, "Approve the project startup model run grants")
	flags.SetOutput(stderr)
	containerImage, connectorManifest := toolContainerFlags(flags)
	project := flags.String("cwd", ".", "Project directory")
	id := flags.String("session", "", "Saved session ID")
	prompt := flags.String("prompt", "", "New user prompt")
	flags.StringVar(prompt, "p", "", "New user prompt (alias for --prompt)")
	machine := flags.Bool("json", false, "Emit the new assignment result as JSON")
	verbose := flags.Bool("verbose", false, "Log model and tool activity to stderr")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *id == "" || strings.TrimSpace(*prompt) == "" {
		return fmt.Errorf("resume requires --session ID and -p TEXT")
	}
	store, err := sessionstate.Open(*project)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, store.Close()) }()
	saved, err := store.Get(*id)
	if err != nil {
		return err
	}
	logger, traces, closeTracing, err := openRunTracing(ctx, *verbose, stderr)
	if err != nil {
		return err
	}
	defer closeTracing()
	config := codeyaml.SessionConfig{
		WorkingDir: *project, Tracing: traces, Logger: logger,
		CompactionLogger: logger, ResolveModel: resolveModel,
	}
	localMessaging, err := codeyaml.IsDefinitionRecipe(saved.Recipe)
	if err != nil {
		return err
	}
	if localMessaging || *containerImage != "" {
		closeBroker, err := bindLocalMessaging(ctx, &config)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, closeBroker()) }()
	}
	placement, err := codeyaml.ApproveToolContainer(ctx, *project, *containerImage, *connectorManifest)
	if err != nil {
		return err
	}
	options := codeyaml.OpenOptions{Recipe: saved.Recipe, OpenMCP: openMCP, ToolContainer: placement}
	dispatch, err := prepareModelRuns(ctx, &config, options, store, *enableModelRuns)
	if err != nil {
		return err
	}
	setup, _, closeResources, err := codeyaml.OpenSession(ctx, config, options)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, closeResources()) }()
	session, err := store.Restore(ctx, &saved, setup)
	if err != nil {
		return err
	}
	if dispatch != nil {
		defer func() { resultErr = errors.Join(resultErr, dispatch.JoinCaller(session)) }()
	}
	return executeAssignment(ctx, session, nil, *id, *prompt, *machine, stdout, stderr)
}

func executeDefinitionAssignment(ctx context.Context, session *sdk.Session, members []sdk.SpawnRequest, id, prompt string, machine bool, stdout, stderr io.Writer) error {
	var children []*sdk.Session
	if len(members) != 0 {
		for i := range members {
			members[i].RecordOnly = true
			members[i].Instruction += "\n\nTeam assignment:\n" + prompt
		}
		var err error
		children, err = session.PrepareChildren(members...)
		if err != nil {
			return errors.Join(err, session.Close(context.Background()))
		}

	}
	return executeAssignment(ctx, session, children, id, prompt, machine, stdout, stderr)
}

func executeAssignment(ctx context.Context, session *sdk.Session, children []*sdk.Session, id, prompt string, machine bool, stdout, stderr io.Writer) (resultErr error) {
	defer func() { resultErr = errors.Join(resultErr, session.Close(context.Background())) }()
	if id != "" && !machine {
		if _, err := fmt.Fprintln(stderr, "session_id", id); err != nil {
			return err
		}
	}
	var result sdk.SessionResult
	var mu sync.Mutex
	var outcomes error
	required := make(map[string]bool, len(children))
	for _, child := range children {
		required[child.ID()] = true
	}
	unsubscribe, err := session.RegisterCallbacks(sdk.SessionCallbacks{AfterTask: []sdk.AfterTaskCallback{func(outcome sdk.TaskResultContext) {
		mu.Lock()
		defer mu.Unlock()
		item := outcome.Result
		result.Usage.Add(item.Usage)
		result.ModelCalls += item.ModelCalls
		result.ToolCalls += item.ToolCalls
		if outcome.Agent.ID == session.ID() {
			result.Text, result.Output, result.StopReason = item.Text, item.Output, item.StopReason
			outcomes = errors.Join(outcomes, outcome.Err)
		} else if required[outcome.Agent.ID] && outcome.Err != nil {
			outcomes = errors.Join(outcomes, fmt.Errorf("required team member %s: %w", outcome.Agent.ID, outcome.Err))
		}
	}}})
	if err != nil {
		return err
	}
	defer unsubscribe()
	runErr := workflow.StartTeam(ctx, session, children, prompt)
	if runErr != nil && id == "" {
		return runErr
	}
	if runErr == nil {
		runErr = session.WaitIdle(ctx)
		if runErr != nil {
			session.Cancel()
			_ = session.WaitClosed(context.WithoutCancel(ctx))
		}
	}
	mu.Lock()
	runErr = errors.Join(runErr, outcomes)
	// The encoder uses a stable snapshot even if a callback was selected before unsubscribe.
	final := result
	mu.Unlock()
	if machine {
		output := struct {
			sdk.SessionResult
			SessionID string `json:"session_id,omitempty"`
			Error     string `json:"error,omitempty"`
		}{SessionResult: final, SessionID: id}
		if runErr != nil {
			output.Error = runErr.Error()
		}
		if err := json.NewEncoder(stdout).Encode(output); err != nil {
			return errors.Join(runErr, err)
		}
	} else if final.Text != "" {
		if _, err := fmt.Fprintln(stdout, final.Text); err != nil {
			return errors.Join(runErr, err)
		}
	}
	return runErr
}

func openRunTracing(ctx context.Context, verbose bool, stderr io.Writer) (*slog.Logger, *tracing.Provider, func(), error) {
	processors := []tracing.Processor{jsontrace.NewProcessor(stderr, jsontrace.WithStarts(verbose))}
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}
	logHandler := slog.Handler(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: level}))
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT") != "" {
		processor, err := oteladapter.NewEnvironmentProcessor(ctx, oteladapter.Config{ServiceName: "zenloop-code"})
		if err != nil {
			return nil, nil, nil, err
		}
		processors = append(processors, processor)
		logHandler = slog.NewMultiHandler(logHandler, processor.LogHandler())
	}
	logger := slog.New(logHandler)
	traces, err := tracing.NewProvider(tracing.Config{Processors: processors, Logger: logger})
	if err != nil {
		return nil, nil, nil, err
	}
	closeTracing := func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := traces.Shutdown(cleanup); err != nil {
			logger.Error("tracing shutdown failed")
		}
	}
	return logger, traces, closeTracing, nil
}

// runServe is a supervised worker; stdin owns its lifetime after authentication.
func runServe(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (result error) {
	flags := flag.NewFlagSet("zlc serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	enableModelRuns := flags.Bool("enable-model-runs", false, "Approve the project startup model run grants")
	containerImage, connectorManifest := toolContainerFlags(flags)
	cwd := flags.String("cwd", ".", "Project directory")
	address := flags.String("listen", "127.0.0.1:0", "Loopback worker address")
	broker := brokerclient.Config{}
	flags.StringVar(&broker.Namespace, "broker-namespace", "", "Namespace of a shared Code broker")
	flags.StringVar(&broker.SocketPath, "broker-socket", "", "Absolute path to the broker Unix socket")
	flags.StringVar(&broker.Endpoint, "broker-endpoint", "", "Broker HTTPS origin")
	ca := flags.String("broker-ca", "", "Trusted broker CA PEM file")
	cert := flags.String("broker-cert", "", "Broker client certificate PEM file")
	key := flags.String("broker-key", "", "Broker client private key PEM file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected serve arguments")
	}
	host, _, err := net.SplitHostPort(*address)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return fmt.Errorf("serve requires a loopback IP address")
	}
	var brokerConfig *brokerclient.Config
	forBroker := false
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "broker-namespace", "broker-socket", "broker-endpoint", "broker-ca", "broker-cert", "broker-key":
			forBroker = true
		}
	})
	if forBroker {
		if err := configureServeBroker(&broker, *ca, *cert, *key); err != nil {
			return err
		}
		brokerConfig = &broker
	}
	reader := bufio.NewReader(stdin)
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("read worker startup: %w", err)
	}
	var startup api.Startup
	if err = json.Unmarshal(line, &startup); err != nil {
		return fmt.Errorf("invalid worker startup")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	backend, err := server.New(ctx, server.Config{ToolContainerImage: *containerImage, MCPConnectorManifest: *connectorManifest, EnableModelRuns: *enableModelRuns, WorkingDir: *cwd, Token: startup.Token, Broker: brokerConfig, OpenMCP: openMCP})
	if err != nil {
		return err
	}
	defer func() {
		wait, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		result = errors.Join(result, backend.Close(wait))
	}()
	listener, err := net.Listen("tcp", *address)
	if err != nil {
		return err
	}
	go func() { _, _ = io.Copy(io.Discard, reader); cancel() }()
	httpServer := &http.Server{Handler: backend.Handler(), ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- httpServer.Serve(listener) }()
	if err = json.NewEncoder(stdout).Encode(api.Ready{Version: api.Version, URL: "http://" + listener.Addr().String()}); err != nil {
		_ = httpServer.Close()
		return err
	}
	select {
	case <-ctx.Done():
		_ = httpServer.Close()
		return nil
	case err := <-done:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}

func configureServeBroker(cfg *brokerclient.Config, ca, cert, key string) error {
	if cfg.Namespace == "" || (cfg.SocketPath == "") == (cfg.Endpoint == "") {
		return fmt.Errorf("broker requires --broker-namespace and exactly one of --broker-socket or --broker-endpoint")
	}
	if cfg.SocketPath != "" {
		if ca != "" || cert != "" || key != "" {
			return fmt.Errorf("broker TLS options require --broker-endpoint")
		}
		return nil
	}
	if ca == "" || cert == "" || key == "" {
		return fmt.Errorf("--broker-endpoint requires --broker-ca, --broker-cert, and --broker-key")
	}
	pem, err := os.ReadFile(ca)
	if err != nil {
		return fmt.Errorf("load broker CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return fmt.Errorf("broker CA file contains no certificates")
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return fmt.Errorf("load broker client certificate: %w", err)
	}
	cfg.TLSConfig = &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}
	return nil
}

func runSettings(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("settings requires inspect or reload")
	}
	action := args[0]
	if action != "inspect" && action != "reload" {
		return fmt.Errorf("unknown settings action %q", action)
	}
	flags := flag.NewFlagSet("settings "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	project := flags.String("cwd", ".", "Project directory for local inspection")
	worker := flags.String("worker", "", "Loopback worker URL")
	session := flags.String("session", "", "Session ID")
	agent := flags.String("agent", "", "Agent ID")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected settings arguments")
	}
	encoder := json.NewEncoder(stdout)
	if *worker == "" {
		if action != "inspect" || *session != "" || *agent != "" {
			return fmt.Errorf("agent settings require --worker, --session, and --agent")
		}
		settings, err := codeyaml.InspectProject(ctx, *project, authInspectKeychain)
		if err != nil {
			return err
		}
		return encoder.Encode(settings)
	}
	if *project != "." {
		return fmt.Errorf("--cwd applies only to local settings inspection")
	}
	c, err := workerClient(*worker)
	if err != nil {
		return err
	}
	defer c.Close()
	switch {
	case action == "inspect" && *session == "" && *agent == "":
		settings, err := c.ProjectSettings(ctx)
		if err != nil {
			return err
		}
		return encoder.Encode(settings)
	case *session == "" || *agent == "":
		return fmt.Errorf("agent settings require --session and --agent")
	case action == "reload":
		settings, err := c.ReloadSettings(ctx, *session, *agent)
		if err != nil {
			return err
		}
		return encoder.Encode(settings)
	default:
		settings, err := c.AgentSettings(ctx, *session, *agent)
		if err != nil {
			return err
		}
		return encoder.Encode(settings)
	}
}

func toolContainerFlags(flags *flag.FlagSet) (image, connectors *string) {
	image = flags.String("tool-container", "", "Run execution tools in an offline container from a trusted local image")
	connectors = flags.String("mcp-connectors", "", "Load approved gateway-backed MCP profiles from an operator manifest")
	return image, connectors
}

var connectMCP func(context.Context, code.MCPConfig, string) (code.MCPCatalog, func() error, error)

func openMCP(ctx context.Context, cfg code.MCPConfig, dir string) (code.MCPCatalog, func() error, error) {
	if len(cfg.Servers) == 0 {
		return nil, func() error { return nil }, nil
	}
	if connectMCP == nil {
		return nil, nil, fmt.Errorf("MCP support is not compiled in; build with -tags zenloop_mcp or zenloop_all")
	}
	connectContext, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return connectMCP(connectContext, cfg, dir)
}

// Adapter build files populate this registry; the standard CLI includes none.
var sandboxFactories = map[string]func(image string) (sandbox.Backend, error){}

func sandboxBackendList() string {
	names := make([]string, 0, len(sandboxFactories))
	for name := range sandboxFactories {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func newSandboxBackend(name, image string) (sandbox.Backend, error) {
	factory, ok := sandboxFactories[name]
	if !ok {
		return nil, fmt.Errorf("sandbox backend %q is not compiled in; enable its adapter build tag with -tags zenloop_sandbox_%s (compiled backends: %s)", name, name, sandboxBackendList())
	}
	return factory(image)
}
