package yaml

import (
	"context"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func reloadForTest(ctx context.Context, s *sdk.Session) (*sdk.OperationHandle, error) {
	h, err := s.Reload(ctx)
	if err != nil {
		return nil, err
	}
	_, err = h.Wait(ctx)
	return h, err
}

func reloadSubagentsForTest(c tool.Context, current *sdk.Agent) ([]*sdk.Agent, error) {
	patch, err := current.Callbacks.ReloadConfig(c, current)
	if err != nil {
		return nil, err
	}
	return *patch.Subagents, nil
}
