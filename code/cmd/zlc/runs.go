package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/client"
	"github.com/tfukaza/zenloop/code/internal/runs"
	"github.com/tfukaza/zenloop/code/internal/sessionstate"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
)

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
