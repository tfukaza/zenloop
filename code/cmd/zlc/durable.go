package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/code/internal/sessionstate"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/telemetry/jsontrace"
	"github.com/tfukaza/zenloop/sdk/telemetry/oteladapter"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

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
	var required map[string]bool
	if len(members) != 0 {
		for i := range members {
			members[i].Instruction += "\n\nTeam assignment:\n" + prompt
		}
		children, err := session.Spawn(members...)
		if err != nil {
			return errors.Join(err, session.Close(context.Background()))
		}
		required = make(map[string]bool, len(children))
		for _, child := range children {
			required[child.ID()] = true
		}
	}
	return executeAssignment(ctx, session, required, id, prompt, machine, stdout, stderr)
}

func executeAssignment(ctx context.Context, session *sdk.Session, required map[string]bool, id, prompt string, machine bool, stdout, stderr io.Writer) (resultErr error) {
	defer func() { resultErr = errors.Join(resultErr, session.Close(context.Background())) }()
	if id != "" && !machine {
		if _, err := fmt.Fprintln(stderr, "session_id", id); err != nil {
			return err
		}
	}
	prior := len(session.Tasks())
	var result sdk.TaskResult
	taskErr := session.Start(prompt)
	if taskErr != nil && id == "" {
		return taskErr
	}
	if taskErr == nil {
		result, taskErr = session.Wait(ctx)
		if idleErr := session.WaitIdle(ctx); idleErr != nil && taskErr == nil {
			taskErr = idleErr
		}
	}
	if ctx.Err() == nil {
		tasks := session.Tasks()
		if len(tasks) > prior {
			var aggregate sdk.TaskResult
			for _, task := range tasks[prior:] {
				item, err := task.Wait(ctx)
				aggregate.Usage.Add(item.Usage)
				aggregate.ModelCalls += item.ModelCalls
				aggregate.ToolCalls += item.ToolCalls
				if required[task.AgentID()] && err != nil {
					taskErr = errors.Join(taskErr, fmt.Errorf("required team member %s: %w", task.AgentID(), err))
				}
				if task.AgentID() == session.ID() {
					aggregate.Text = item.Text
					aggregate.Output = item.Output
					aggregate.StopReason = item.StopReason
					if err != nil {
						taskErr = errors.Join(taskErr, err)
					}
				}
			}
			result = aggregate
		}
	}
	if machine {
		output := struct {
			sdk.TaskResult
			SessionID string `json:"session_id,omitempty"`
			Error     string `json:"error,omitempty"`
		}{TaskResult: result, SessionID: id}
		if taskErr != nil {
			output.Error = taskErr.Error()
		}
		if err := json.NewEncoder(stdout).Encode(output); err != nil {
			return errors.Join(taskErr, err)
		}
	} else if result.Text != "" {
		if _, err := fmt.Fprintln(stdout, result.Text); err != nil {
			return errors.Join(taskErr, err)
		}
	}
	return taskErr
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
