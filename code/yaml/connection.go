package yaml

import (
	"context"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/code/internal/projectpaths"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"io/fs"
	"slices"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type credentialDefinition struct {
	Source   string  `yaml:"source"`
	Variable *string `yaml:"variable"`
}

type clientDefinition struct {
	Provider   string `yaml:"provider"`
	BaseURL    string `yaml:"base_url"`
	Connection struct {
		Credential credentialDefinition `yaml:"credential"`
		Gateway    *struct {
			URL        string               `yaml:"url"`
			Credential credentialDefinition `yaml:"credential"`
		} `yaml:"gateway"`
	} `yaml:"connection"`
}

type sessionDocument struct {
	ModelRuns          code.ModelRunGrants  `yaml:"model_runs"`
	IdleHibernateAfter time.Duration        `yaml:"idle_hibernate_after"`
	Policy             sdk.CapabilityPolicy `yaml:"policy"`
	QueueLimits        struct {
		MaxPending int `yaml:"max_pending"`
		MaxBytes   int `yaml:"max_bytes"`
		BatchSize  int `yaml:"batch_size"`
	} `yaml:"queue_limits"`
	WorkLimits struct {
		MaxBackgroundTools int `yaml:"max_background_tools"`
		MaxSubagentTasks   int `yaml:"max_subagent_tasks"`
	} `yaml:"work_limits"`
	Delivery struct {
		DisableIdleWakeup bool `yaml:"disable_idle_wakeup"`
		Limits            struct {
			MaxMessages      int `yaml:"max_messages"`
			MaxBytes         int `yaml:"max_bytes"`
			MaxRenderedBytes int `yaml:"max_rendered_bytes"`
		} `yaml:"limits"`
	} `yaml:"delivery"`
	Clients map[string]clientDefinition `yaml:"clients"`
}

func (s sessionDocument) settings() code.SessionSettings {
	return code.SessionSettings{ModelRuns: s.ModelRuns, IdleHibernateAfter: s.IdleHibernateAfter, Policy: s.Policy, QueueLimits: sdk.QueueLimits{MaxPending: s.QueueLimits.MaxPending, MaxBytes: s.QueueLimits.MaxBytes, BatchSize: s.QueueLimits.BatchSize}, WorkLimits: sdk.WorkLimits{MaxBackgroundTools: s.WorkLimits.MaxBackgroundTools, MaxSubagentTasks: s.WorkLimits.MaxSubagentTasks}, Delivery: sdk.DeliveryConfig{DisableIdleWakeup: s.Delivery.DisableIdleWakeup, Limits: sdk.DeliveryLimits{MaxMessages: s.Delivery.Limits.MaxMessages, MaxBytes: s.Delivery.Limits.MaxBytes, MaxRenderedBytes: s.Delivery.Limits.MaxRenderedBytes}}}
}

type rootConfig struct {
	MCP      code.MCPConfig                `yaml:"mcp"`
	Session  sessionDocument               `yaml:"session"`
	Defaults agentrecipe.AgentConfigUpdate `yaml:"defaults"`
	Root     agentrecipe.AgentConfigUpdate `yaml:"root"`
}

func fileClients(definitions map[string]clientDefinition) map[string]code.ClientDefinition {
	if definitions == nil {
		return nil
	}
	out := make(map[string]code.ClientDefinition, len(definitions))
	for name, d := range definitions {
		c := provider.ConnectionConfig{Credential: fileCredential(d.Connection.Credential)}
		if g := d.Connection.Gateway; g != nil {
			c.Gateway = &provider.GatewayConfig{URL: g.URL, Credential: fileCredential(g.Credential)}
		}
		out[name] = code.ClientDefinition{Provider: d.Provider, BaseURL: d.BaseURL, Connection: c}
	}
	return out
}

func fileCredential(d credentialDefinition) credential.Config {
	c := credential.Config{Source: credential.Source(d.Source), Variable: variableValue(d.Variable)}
	if c.Source == credential.Keychain {
		c.Store = code.CredentialStore
	}
	return c
}

func variableValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func readRootConfig(ctx context.Context, files *workspace.FS) (rootConfig, error) {
	for _, move := range [][2]string{
		{".agent/config.yaml", rootConfigPath},
		{".agent/subagent", subagentDirectory},
		{".agent/docs", projectpaths.Docs},
		{".agent/skills", projectpaths.Skills},
	} {
		if _, err := files.Stat(move[0]); err == nil {
			return rootConfig{}, fmt.Errorf("legacy Zenloop configuration at %s: migrate to %s", move[0], move[1])
		} else if !errors.Is(err, fs.ErrNotExist) {
			return rootConfig{}, fmt.Errorf("check legacy configuration %s: %w", move[0], err)
		}
	}
	text, err := files.ReadText(ctx, rootConfigPath, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return rootConfig{}, nil
	}
	if err != nil {
		return rootConfig{}, fmt.Errorf("%s: %w", rootConfigPath, err)
	}
	var out rootConfig
	if err := parseConfig(text, &out); err != nil {
		return rootConfig{}, fmt.Errorf("%s: invalid configuration", rootConfigPath)
	}
	for _, d := range out.Session.Clients {
		if c := d.Connection.Credential; c.Variable != nil && c.Source != "env" {
			return rootConfig{}, errors.New("only env credentials accept variable")
		}
		if g := d.Connection.Gateway; g != nil && g.Credential.Variable != nil && g.Credential.Source != "env" {
			return rootConfig{}, errors.New("only env credentials accept variable")
		}
	}
	for name, d := range fileClients(out.Session.Clients) {
		if !slices.Contains(code.Providers(), d.Provider) {
			return rootConfig{}, fmt.Errorf("client %q: provider is not compiled in", name)
		}
		if err := d.Connection.Validate(); err != nil {
			return rootConfig{}, err
		}
		if d.Connection.Credential.Source == credential.Callback || (d.Connection.Gateway != nil && d.Connection.Gateway.Credential.Source == credential.Callback) {
			return rootConfig{}, errors.New("YAML cannot configure callbacks")
		}
	}

	return out, nil
}

// LoadClientDefinitions validates client declarations without constructing clients or reading secrets.
func LoadClientDefinitions(ctx context.Context, workingDir string) (connection map[string]code.ClientDefinition, err error) {
	if ctx == nil {
		return connection, errors.New("context is required")
	}
	if err := ctx.Err(); err != nil {
		return connection, err
	}
	files, err := workspace.Open(workingDir)
	if err != nil {
		return connection, err
	}
	defer func() { err = errors.Join(err, files.Close()) }()
	root, err := readRootConfig(ctx, files)
	if err != nil {
		return connection, err
	}
	return fileClients(root.Session.Clients), nil
}
