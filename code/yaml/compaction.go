package yaml

import (
	"context"
	"errors"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// LoadCompaction reads .zenloop/config.yaml alongside ordinary harness settings,
// applies RootOverrides, and binds the coder's default policy without inference.
// Disabled configuration returns nil. Automatic budgets resolve the effective
// model's input-window metadata at each callback invocation. It does not discover
// agents or skills. Model is not needed when using the callback's agent model.
func LoadCompaction(ctx context.Context, cfg SessionConfig) (callback sdk.ManageContextCallback, err error) {
	defer func() {
		if err != nil {
			callback = nil
			err = &sdk.ConfigError{Err: err}
		}
	}()
	if ctx == nil {
		return nil, errors.New("context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, err := workspace.Open(cfg.WorkingDir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, files.Close()) }()
	baseline, connection, err := loadBaseline(ctx, files, cfg.Clients)
	if err != nil {
		return nil, err
	}
	bindings, err := code.ConfigureClients(code.Bindings(cfg), connection)
	if err != nil {
		return nil, err
	}
	settings, err := code.ResolveAgentConfig(baseline, cfg.RootOverrides)
	if err != nil {
		return nil, err
	}
	return code.BindCompaction(ctx, bindings, settings.Compaction, settings.Model.InputContextWindowTokens)
}
