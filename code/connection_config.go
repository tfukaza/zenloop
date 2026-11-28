package code

import (
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/credential"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
)

// CredentialStore is the native keychain identity used by Zenloop Code.
const CredentialStore = credential.KeychainStore("com.zenloop.api-keys")

// ClientDefinition configures one compiled provider connection without model settings.
type ClientDefinition struct {
	Provider   string
	BaseURL    string
	Connection provider.ConnectionConfig
}

type projectClient struct {
	model.Client
	definition ClientDefinition
}

// DefaultClientDefinitions returns environment-default clients for compiled providers.
func DefaultClientDefinitions() map[string]ClientDefinition {
	definitions := make(map[string]ClientDefinition)
	for _, name := range Providers() {
		definitions[name] = ClientDefinition{Provider: name, Connection: provider.EnvironmentConnection()}
	}
	return definitions
}

// ConfigureClients selects host clients or constructs an immutable project registry.
func ConfigureClients(cfg Bindings, project map[string]ClientDefinition) (Bindings, error) {
	if cfg.Clients == nil {
		if project == nil {
			project = DefaultClientDefinitions()
		}
		clients := make(map[string]model.Client, len(project))
		for name, d := range project {
			constructor, ok := clientConstructors[d.Provider]
			if !ok {
				return cfg, fmt.Errorf("client %q: provider %q is not compiled in", name, d.Provider)
			}
			d.Connection = projectConnection(d.Connection)
			client, err := constructor(d)
			if err != nil {
				return cfg, fmt.Errorf("client %q: %w", name, err)
			}
			clients[name] = &projectClient{Client: client, definition: d}
		}
		var err error
		cfg.Clients, err = model.NewClientSet(clients)
		if err != nil {
			return cfg, err
		}
	}
	if hasGateway(cfg.Clients) && (cfg.Model != nil || cfg.ResolveModel != nil) {
		return cfg, errors.New("gateway mode requires built-in model binding")
	}
	return cfg, nil
}

func hasGateway(clients *model.ClientSet) bool {
	for _, client := range clients.All() {
		if p, ok := client.(*projectClient); ok && p.definition.Connection.Gateway != nil {
			return true
		}
		if p, ok := client.(interface {
			ConnectionConfig() provider.ConnectionConfig
		}); ok && p.ConnectionConfig().Gateway != nil {
			return true
		}
	}
	return false
}

// ValidateGatewayModels enforces registry binding for every reachable recipe.
func ValidateGatewayModels(d *sdk.Agent, clients *model.ClientSet, seen map[*sdk.Agent]bool) error {
	if d == nil || seen[d] {
		return nil
	}
	seen[d] = true
	if !clients.Owns(d.Parameters.Model) {
		return errors.New("gateway mode requires all models to be bound through the session client registry")
	}
	for _, child := range d.Subagents {
		if err := ValidateGatewayModels(child, clients, seen); err != nil {
			return err
		}
	}
	return nil
}

// RetainClients validates reload configuration and reuses the session registry.
// Host registries are retained by identity; project sources compare declarations only.
func RetainClients(current *model.ClientSet, host *model.ClientSet, definitions map[string]ClientDefinition) (*model.ClientSet, error) {
	if host != nil {
		if host != current {
			return nil, errors.New("clients cannot change during a session; start a new session")
		}
		return current, nil
	}
	if definitions == nil {
		definitions = DefaultClientDefinitions()
	}
	previous := current.All()
	if len(previous) != len(definitions) {
		return nil, errors.New("clients cannot change during a session; start a new session")
	}
	for name, d := range definitions {
		client, ok := previous[name].(*projectClient)
		if !ok || !sameClientDefinition(client.definition, d) {
			return nil, errors.New("clients cannot change during a session; start a new session")
		}
	}
	return current, nil
}

func sameClientDefinition(a, b ClientDefinition) bool {
	if a.Provider != b.Provider || a.BaseURL != b.BaseURL {
		return false
	}
	x, y := projectConnection(a.Connection), projectConnection(b.Connection)
	if x.Authenticate != nil || y.Authenticate != nil || x.Credential.Source != y.Credential.Source || x.Credential.Variable != y.Credential.Variable || x.Credential.Store != y.Credential.Store || x.Credential.Source == "callback" {
		return false
	}
	if x.Gateway == nil || y.Gateway == nil {
		return x.Gateway == nil && y.Gateway == nil
	}
	return x.Gateway.Authenticate == nil && y.Gateway.Authenticate == nil && x.Gateway.Credential.Source != "callback" && x.Gateway.URL == y.Gateway.URL && x.Gateway.Credential.Source == y.Gateway.Credential.Source && x.Gateway.Credential.Variable == y.Gateway.Credential.Variable && x.Gateway.Credential.Store == y.Gateway.Credential.Store
}

func projectConnection(c provider.ConnectionConfig) provider.ConnectionConfig {
	c = c.Clone()
	if c.Gateway != nil {
		if c.Gateway.Credential.Source == credential.Keychain && c.Gateway.Credential.Store == "" {
			c.Gateway.Credential.Store = CredentialStore
		}
		return c
	}
	if c.Authenticate == nil && c.Credential.IsZero() {
		return provider.EnvironmentConnection()
	}
	if c.Credential.Source == credential.Keychain && c.Credential.Store == "" {
		c.Credential.Store = CredentialStore
	}
	return c
}
