package yaml_test

import (
	"context"
	"github.com/tfukaza/zenloop/sdk"
)

// reloadForTest waits for validation so rejection assertions observe application.
func reloadForTest(ctx context.Context, s *sdk.Session) (*sdk.OperationHandle, error) {
	h, err := s.Reload(ctx)
	if err != nil {
		return nil, err
	}
	_, err = h.Wait(ctx)
	return h, err
}
