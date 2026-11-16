package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"

	"github.com/tfukaza/zenloop/sdk/credential"
)

var authStoreKeychain = credential.StoreKeychain
var authDeleteKeychain = credential.DeleteKeychain
var authInspectKeychain = credential.InspectKeychain
var authAuthorizeKeychain = credential.AuthorizeKeychain

func runAuth(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(args) == 0 {
		return fmt.Errorf("usage: zlc auth <login PROVIDER [--stdin]|authorize PROVIDER|logout PROVIDER|status>")
	}
	if args[0] == "status" {
		return runAuthStatus(ctx, args[1:], stdout, stderr)
	}
	if args[0] != "login" && args[0] != "logout" && args[0] != "authorize" {
		return fmt.Errorf("unknown auth command; use login, authorize, logout, or status")
	}
	if len(args) < 2 || (args[1] != "proxy" && !slices.Contains(providerNames(), args[1])) {
		return fmt.Errorf("choose proxy or a compiled provider: %v", providerNames())
	}
	action, provider := args[0], args[1]
	flags := flag.NewFlagSet("auth "+action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var fromStdin bool
	if action == "login" {
		flags.BoolVar(&fromStdin, "stdin", false, "Read API key from stdin instead of prompting")
	}
	if err := flags.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err = fmt.Fprintf(stdout, "Usage: zlc auth %s PROVIDER", action)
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
	if action == "authorize" {
		if err := authAuthorizeKeychain(ctx, provider); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout, "Verified unattended keychain read access for", provider, "using this executable (provider API access was not checked; environment overrides remain unchanged).")
		return err
	}
	if action == "logout" {
		if err := authDeleteKeychain(ctx, provider); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout, "Removed local keychain entry for", provider, "(provider key was not revoked; environment credentials were unchanged).")
		return err
	}
	key, err := readAuthKey(ctx, stdin, stderr, provider, fromStdin)
	if err != nil {
		return err
	}
	if err := authStoreKeychain(ctx, provider, key); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, "Saved key in the OS keychain for", provider, "(environment overrides remain unchanged).")
	return err
}
