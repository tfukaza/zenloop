//go:build (!darwin && !linux) || (darwin && !cgo)

package credential

import "context"

func platformKeychain(context.Context, keychainOperation, string, string, string) (string, KeychainState, error) {
	return "", KeychainUnavailable, nil
}
