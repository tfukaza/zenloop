package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/tfukaza/zenloop/code/internal/credentialstatus"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
)

func runAuthStatus(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("auth status", flag.ContinueOnError)
	flags.SetOutput(stderr)
	cwd := flags.String("cwd", "", "Project directory for .zenloop/config.yaml")
	jsonOutput := flags.Bool("json", false, "Emit connection and credential metadata as JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("auth status takes no positional arguments")
	}
	definitions, err := codeyaml.LoadClientDefinitions(ctx, *cwd)
	if err != nil {
		return err
	}
	statuses, err := credentialstatus.Project(ctx, definitions, authInspectKeychain, true)
	if err != nil {
		return err
	}

	if *jsonOutput {
		return json.NewEncoder(stdout).Encode(statuses)
	}
	for _, status := range statuses {
		if _, err := fmt.Fprintf(stdout, "%s source=%s route=%s auth=%s reference=%s state=%s\n", status.Client+" ("+status.Provider+")", status.Source, status.Route, status.Auth, status.Reference, status.State); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(stdout, "Environment status reports presence only. Keychain status reports entry metadata only; read access and endpoint access are unverified.")
	return err
}
