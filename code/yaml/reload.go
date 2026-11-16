package yaml

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/tfukaza/zenloop/code"

	"github.com/tfukaza/zenloop/sdk"
)

// ReloadSession reloads the harness files and queues one root update.
// Go callbacks other than the harness-managed ManageContext survive reloads.
// RootOverrides, ManageContext, Model, and compiled Subagents must
// be supplied again to retain those host overrides. It never reopens session
// filesystem or transcript resources. TranscriptDir is ignored, and changes take
// effect at the next completion boundary.
func ReloadSession(ctx context.Context, session *sdk.Session, cfg SessionConfig) (*sdk.OperationHandle, error) {
	if ctx == nil {
		return nil, &sdk.ConfigError{Err: fmt.Errorf("context is required")}
	}
	if session == nil {
		return nil, &sdk.ConfigError{Err: fmt.Errorf("session is required")}
	}
	if cfg.WorkingDir == "" {
		cfg.WorkingDir = session.WorkingDir()
	}
	directory, err := filepath.Abs(cfg.WorkingDir)
	if err != nil {
		return nil, &sdk.ConfigError{Err: err}
	}
	if directory != session.WorkingDir() {
		return nil, &sdk.ConfigError{Err: fmt.Errorf("reload cannot change the session working directory")}
	}
	cfg.TranscriptDir = ""
	document, err := load(ctx, session.Files())
	if err != nil {
		return nil, &sdk.ConfigError{Err: err}
	}
	retained, err := code.RetainClients(session.Clients(), cfg.Clients, document.Clients)
	if err != nil {
		return nil, &sdk.ConfigError{Err: err}
	}
	loaded, err := bindDocument(ctx, cfg, document, session.WorkingDir(), retained)
	if err != nil {
		return nil, &sdk.ConfigError{Err: err}
	}
	root := loaded.Root

	p := root.Parameters
	return session.Update(ctx, sdk.AgentUpdate{
		Name: &root.Name, Description: &root.Description,
		Policy: &root.Policy, Capabilities: root.Capabilities,
		OutputSchema: &root.OutputSchema,
		Parameters: sdk.AgentParametersUpdate{
			Model: &p.Model, SystemPrompt: &p.SystemPrompt, DeleteOnTaskEnd: &p.DeleteOnTaskEnd,
			MaxModelCalls: &p.MaxModelCalls, MaxConcurrentTools: &p.MaxConcurrentTools,
			ModelTimeout: &p.ModelTimeout, ToolTimeout: &p.ToolTimeout, SubagentLifetime: &p.SubagentLifetime,
		},
		Tools: &root.Tools, Skills: &root.Skills, Subagents: &root.Subagents,
		Callbacks: sdk.AgentCallbacksUpdate{ManageContext: &root.Callbacks.ManageContext},
	})
}
