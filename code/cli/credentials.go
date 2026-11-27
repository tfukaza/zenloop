package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/tfukaza/zenloop/code"
	"io"
	"os"
	"sort"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/sdk/credential"
)

type credentialStatus struct {
	Client    string `json:"client"`
	Provider  string `json:"provider"`
	Source    string `json:"source"`
	Route     string `json:"route,omitempty"`
	Auth      string `json:"auth,omitempty"`
	Reference string `json:"reference,omitempty"`
	State     string `json:"state"`
}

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
	if definitions == nil {
		definitions = code.DefaultClientDefinitions()
	}
	names := make([]string, 0, len(definitions))
	for name := range definitions {
		names = append(names, name)
	}
	sort.Strings(names)
	var statuses []credentialStatus
	for _, name := range names {
		d := definitions[name]
		source := d.Connection.Credential
		account := d.Provider
		if d.Connection.Gateway != nil {
			source = d.Connection.Gateway.Credential
			account = "proxy"
		}
		status, err := directCredentialStatus(ctx, account, source)
		if err != nil {
			return err
		}
		status.Client = name
		status.Provider = d.Provider
		if g := d.Connection.Gateway; g != nil {
			status.Auth = status.Source
			status.Source = "gateway"
			status.Route = g.URL
		}
		statuses = append(statuses, status)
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

func directCredentialStatus(ctx context.Context, account string, config credential.Config) (credentialStatus, error) {
	if err := ctx.Err(); err != nil {
		return credentialStatus{}, err
	}
	if config.Source == credential.None {
		return credentialStatus{Source: "none", State: "disabled"}, nil
	}
	if config.Source == credential.Callback {
		return credentialStatus{Source: "callback", State: "unverified"}, nil
	}
	if config.Source == credential.Keychain {
		state, err := authInspectKeychain(ctx, account)
		return credentialStatus{Source: "keychain", Reference: "com.zenloop.api-keys/" + account, State: string(state)}, err
	}
	names := []string{config.Variable}
	if config.Variable == "" {
		names = credential.EnvironmentVariables(account)
	}
	for _, name := range names {
		if _, ok := os.LookupEnv(name); ok {
			return credentialStatus{Source: "env", Reference: name, State: "set"}, nil
		}
	}
	reference := ""
	if len(names) > 0 {
		reference = names[0]
	}
	return credentialStatus{Source: "env", Reference: reference, State: "missing"}, nil
}
