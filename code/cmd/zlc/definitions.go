package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/tfukaza/zenloop/code/internal/agentdirectory"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
)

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
