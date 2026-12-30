// Package credentialstatus projects credential metadata without reading values.
package credentialstatus

import (
	"context"
	"maps"
	"net/url"
	"os"
	"slices"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/provider"
)

// InspectKeychain reads local entry metadata without requesting the credential.
type InspectKeychain func(context.Context, string) (credential.KeychainState, error)

// Project reports credentials in client name order.
func Project(ctx context.Context, definitions map[string]code.ClientDefinition, inspect InspectKeychain, includeGatewayPath bool) ([]api.CredentialStatus, error) {
	if inspect == nil {
		inspect = code.CredentialStore.Inspect
	}
	if definitions == nil {
		definitions = code.DefaultClientDefinitions()
	}
	statuses := make([]api.CredentialStatus, 0, len(definitions))
	for _, name := range slices.Sorted(maps.Keys(definitions)) {
		d := definitions[name]
		config, account := d.Connection.Credential, d.Provider
		gateway := d.Connection.Gateway
		if gateway != nil {
			config, account = gateway.Credential, provider.GatewayCredentialAccount
		}
		status, err := direct(ctx, account, config, inspect)
		if err != nil {
			return nil, err
		}
		status.Client, status.Provider = name, d.Provider
		if gateway != nil {
			status.Auth, status.Source = status.Source, "gateway"
			if route, err := url.Parse(gateway.URL); err == nil {
				route.User, route.RawQuery, route.Fragment, route.RawFragment, route.ForceQuery = nil, "", "", "", false
				if !includeGatewayPath {
					route.Path, route.RawPath = "", ""
				}
				status.Route = route.String()
			}
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

func direct(ctx context.Context, account string, config credential.Config, inspect InspectKeychain) (api.CredentialStatus, error) {
	if err := ctx.Err(); err != nil {
		return api.CredentialStatus{}, err
	}
	if config.Source == credential.None {
		return api.CredentialStatus{Source: "none", State: "disabled"}, nil
	}
	if config.Source == credential.Callback {
		return api.CredentialStatus{Source: "callback", State: "unverified"}, nil
	}
	if config.Source == credential.Keychain {
		state, err := inspect(ctx, account)
		return api.CredentialStatus{Source: "keychain", Reference: "com.zenloop.api-keys/" + account, State: string(state)}, err
	}
	names := []string{config.Variable}
	if config.Variable == "" {
		names = credential.EnvironmentVariables(account)
	}
	for _, name := range names {
		if _, ok := os.LookupEnv(name); ok {
			return api.CredentialStatus{Source: "env", Reference: name, State: "set"}, nil
		}
	}
	reference := ""
	if len(names) > 0 {
		reference = names[0]
	}
	return api.CredentialStatus{Source: "env", Reference: reference, State: "missing"}, nil
}
