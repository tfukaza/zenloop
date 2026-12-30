package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/internal/credentialstatus"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/provider"
	"golang.org/x/term"
)

var authStoreKeychain = code.CredentialStore.Store
var authDeleteKeychain = code.CredentialStore.Delete
var authInspectKeychain = code.CredentialStore.Inspect
var authAuthorizeKeychain = code.CredentialStore.Authorize

func runAuth(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(args) == 0 {
		return fmt.Errorf("usage: zlc auth <login TARGET [--stdin]|authorize TARGET|logout TARGET|status>")
	}
	if args[0] == "status" {
		return runAuthStatus(ctx, args[1:], stdout, stderr)
	}
	if args[0] != "login" && args[0] != "logout" && args[0] != "authorize" {
		return fmt.Errorf("unknown auth command; use login, authorize, logout, or status")
	}
	if len(args) < 2 {
		return fmt.Errorf("choose mcp:<name>, proxy, or a compiled provider: %v", providerNames())
	}
	action, target := args[0], args[1]
	flags := flag.NewFlagSet("auth "+action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	cwd := flags.String("cwd", "", "Project directory for mcp:<name>")
	var fromStdin bool
	if action == "login" {
		flags.BoolVar(&fromStdin, "stdin", false, "Read API key from stdin instead of prompting")
	}
	if err := flags.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err = fmt.Fprintf(stdout, "Usage: zlc auth %s TARGET [--cwd DIR]", action)
			if err == nil && action == "login" {
				_, err = fmt.Fprint(stdout, " [--stdin]")
			}
			if err == nil {
				_, err = fmt.Fprintln(stdout)
			}
			return err
		}
		return fmt.Errorf("invalid auth options; keys must be entered through the prompt or --stdin")
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("auth %s takes no key or extra positional arguments", action)
	}
	account := target
	if name, isMCP := strings.CutPrefix(target, "mcp:"); isMCP {
		config, err := codeyaml.LoadMCPConfig(ctx, *cwd)
		if err != nil {
			return err
		}
		server, ok := config.Servers[name]
		if !ok {
			return fmt.Errorf("MCP server %q is not configured", name)
		}
		source, binding, err := server.CredentialBinding(name)
		if err != nil {
			return err
		}
		if source.Source != credential.Keychain {
			return fmt.Errorf("MCP server %q requires keychain credentials for auth %s", name, action)
		}
		account = binding
	} else if target != provider.GatewayCredentialAccount && !slices.Contains(providerNames(), target) {
		return fmt.Errorf("choose mcp:<name>, proxy, or a compiled provider: %v", providerNames())
	}
	if action == "authorize" {
		if err := authAuthorizeKeychain(ctx, account); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout, "Verified unattended keychain read access for", target, "using this executable (remote access was not checked; environment overrides remain unchanged).")
		return err
	}
	if action == "logout" {
		if err := authDeleteKeychain(ctx, account); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout, "Removed local keychain entry for", target, "(remote credential was not revoked; environment credentials were unchanged).")
		return err
	}
	key, err := readAuthKey(ctx, stdin, stderr, target, fromStdin)
	if err != nil {
		return err
	}
	if err := authStoreKeychain(ctx, account, key); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, "Saved key in the OS keychain for", target, "(environment overrides remain unchanged).")
	return err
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

// authReadError preserves reader failure identity without displaying arbitrary text.
type authReadError struct{ cause error }

func (e authReadError) Error() string { return "cannot read API key" }
func (e authReadError) Unwrap() error { return e.cause }

func readAuthKey(ctx context.Context, input io.Reader, output io.Writer, provider string, fromStdin bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	file, isFile := input.(*os.File)
	terminal := isFile && term.IsTerminal(int(file.Fd()))
	if !fromStdin {
		if !terminal {
			return "", fmt.Errorf("login needs terminal stdin; use --stdin explicitly for piped input")
		}
		return readTerminalKey(ctx, file, output, provider)
	}
	if terminal {
		return "", fmt.Errorf("use login without --stdin for hidden terminal input")
	}
	var data []byte
	var err error
	if isFile {
		data, err = readAuthFile(ctx, file)
	} else {
		data, err = io.ReadAll(io.LimitReader(input, credential.MaxBytes+1))
	}
	if err != nil {
		return "", authReadError{err}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return credential.Validate(string(data))
}
