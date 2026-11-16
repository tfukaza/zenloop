package credential

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const keychainService = "com.zenloop.api-keys"

// KeychainState describes credential metadata without exposing the credential.
type KeychainState string

const (
	KeychainPresent     KeychainState = "present"
	KeychainMissing     KeychainState = "missing"
	KeychainLocked      KeychainState = "locked"
	KeychainUnavailable KeychainState = "unavailable"
	KeychainDenied      KeychainState = "denied"
)

// KeychainError identifies a native keychain failure without exposing secret
// values or arbitrary backend diagnostics. Unknown states render as unavailable.
type KeychainError struct {
	State KeychainState
}

// Error returns fixed recovery guidance without echoing unknown state values.
func (e *KeychainError) Error() string {
	if e == nil {
		return "keychain unavailable"
	}
	switch e.State {
	case KeychainMissing:
		return "keychain entry missing; store a credential explicitly or select environment credentials"
	case KeychainLocked:
		return "keychain locked; unlock it through your OS or select environment credentials"
	case KeychainDenied:
		return "keychain access denied; authorize access through your OS or select environment credentials"
	default:
		return "keychain unavailable; an unlocked native OS store is required, or select environment credentials"
	}
}

type keychainOperation uint8

const (
	keychainRead keychainOperation = iota
	keychainStore
	keychainDelete
	keychainInspect
	keychainAuthorize
)

// keychainBackend is replaced only by serial package tests, never application code.
var keychainBackend = platformKeychain

func readKeychain(ctx context.Context, provider string) (string, error) {
	key, state, err := callKeychain(ctx, keychainRead, provider, "")
	if err != nil {
		return "", err
	}
	if state != KeychainPresent {
		return "", keychainStateError(state)
	}
	return Validate(key)
}

// AuthorizeKeychain verifies read access to an existing provider entry. On macOS
// it permits an approval dialog, then verifies access again without prompting.
// Linux only checks existing access. It never unlocks the store, replaces a key,
// returns secret bytes, or changes permissions without the user's OS approval.
// Use a caller deadline appropriate for user interaction; a displayed synchronous
// macOS dialog cannot be interrupted by context cancellation. Embedders must
// coordinate with other users of Security.framework's process-wide UI policy.
func AuthorizeKeychain(ctx context.Context, provider string) error {
	value, state, err := callKeychain(ctx, keychainAuthorize, provider, "")
	if err != nil {
		return err
	}
	if state != KeychainPresent {
		return keychainStateError(state)
	}
	if _, err := Validate(value); err != nil {
		return err
	}
	_, err = readKeychain(ctx, provider)
	return err
}

// StoreKeychain replaces the provider's local entry in the unlocked OS store.
// It never changes the OS store's lock state or persists a plaintext fallback.
func StoreKeychain(ctx context.Context, provider, key string) error {
	normalized, err := Validate(key)
	if err != nil {
		return err
	}
	_, state, err := callKeychain(ctx, keychainStore, provider, normalized)
	if err != nil {
		return err
	}
	if state != KeychainPresent {
		return keychainStateError(state)
	}
	return nil
}

// DeleteKeychain removes only the provider's local entry. A missing entry succeeds;
// removal does not revoke the provider key or change an external helper's store.
func DeleteKeychain(ctx context.Context, provider string) error {
	_, state, err := callKeychain(ctx, keychainDelete, provider, "")
	if err != nil {
		return err
	}
	if state != KeychainPresent && state != KeychainMissing {
		return keychainStateError(state)
	}
	return nil
}

// InspectKeychain reads entry metadata only; it never retrieves credential bytes.
// Missing, locked, denied, and unavailable stores are returned as states, not errors.
func InspectKeychain(ctx context.Context, provider string) (KeychainState, error) {
	_, state, err := callKeychain(ctx, keychainInspect, provider, "")
	return state, err
}

// callKeychain bounds D-Bus operations and checks cancellation around synchronous
// native macOS calls. Authorization retains the caller's deadline for the OS
// dialog. Ordinary calls use a ten-second limit and never permit UI.
func callKeychain(ctx context.Context, op keychainOperation, provider, key string) (string, KeychainState, error) {
	if err := checkContext(ctx); err != nil {
		return "", KeychainUnavailable, err
	}
	if !validProvider(provider) {
		return "", KeychainUnavailable, fmt.Errorf("invalid keychain provider")
	}
	if op != keychainAuthorize {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	value, state, err := keychainBackend(ctx, op, provider, key)
	if ctx.Err() != nil {
		return "", KeychainUnavailable, ctx.Err()
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return "", state, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return "", state, context.DeadlineExceeded
		}
		return "", state, keychainStateError(state)
	}
	return value, state, nil
}

func validProvider(provider string) bool {
	if len(provider) == 0 || len(provider) > 128 {
		return false
	}
	for _, c := range provider {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func keychainStateError(state KeychainState) error {
	switch state {
	case KeychainMissing, KeychainLocked, KeychainDenied, KeychainUnavailable:
		return &KeychainError{State: state}
	default:
		return &KeychainError{State: KeychainUnavailable}
	}
}
