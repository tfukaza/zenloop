//go:build !linux && !darwin

package toolcontainer

import (
	"context"
	"fmt"
	"os"
)

func leaseDir(string) (string, error) {
	return "", fmt.Errorf("offline containers require macOS or Linux")
}
func lockLease(string, bool) (*os.File, error) {
	return nil, fmt.Errorf("container leases unavailable")
}
func (*Manager) reap(context.Context, string) error {
	return fmt.Errorf("container leases unavailable")
}
func (*Manager) remove(context.Context, string, string) error {
	return fmt.Errorf("container leases unavailable")
}
