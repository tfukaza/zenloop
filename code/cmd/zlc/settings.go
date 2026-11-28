package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"
)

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
