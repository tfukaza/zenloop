package credential

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAuthorizeKeychainVerifiesUnattendedAccess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		states []KeychainState
		want   KeychainState
	}{
		{"persistent approval", []KeychainState{KeychainPresent, KeychainPresent}, ""},
		{"temporary approval", []KeychainState{KeychainPresent, KeychainDenied}, KeychainDenied},
		{"denied", []KeychainState{KeychainDenied}, KeychainDenied},
		{"missing", []KeychainState{KeychainMissing}, KeychainMissing},
		{"locked", []KeychainState{KeychainLocked}, KeychainLocked},
		{"unavailable", []KeychainState{KeychainUnavailable}, KeychainUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := keychainBackend
			t.Cleanup(func() { keychainBackend = old })
			var operations []keychainOperation
			keychainBackend = func(ctx context.Context, op keychainOperation, _, provider, key string) (string, KeychainState, error) {
				if provider != "anthropic" || key != "" {
					t.Error("authorization received a different provider or a replacement secret")
				}
				if len(operations) >= len(tc.states) {
					t.Fatal("unexpected additional keychain operation")
				}
				operations = append(operations, op)
				return "private-value", tc.states[len(operations)-1], nil
			}
			err := KeychainStore("com.zenloop.api-keys").Authorize(t.Context(), "anthropic")
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var stateErr *KeychainError
				if !errors.As(err, &stateErr) || stateErr.State != tc.want {
					t.Fatalf("authorization error=%v, want state %s", err, tc.want)
				}
			}
			want := []keychainOperation{keychainAuthorize}
			if len(tc.states) == 2 {
				want = append(want, keychainRead)
			}
			if !reflect.DeepEqual(operations, want) {
				t.Fatalf("operations=%v want %v", operations, want)
			}
			if strings.Contains(fmt.Sprint(err), "private-value") {
				t.Fatal("authorization exposed the secret")
			}
		})
	}
}

func TestAuthorizeKeychainValidationAndCancellation(t *testing.T) {
	old := keychainBackend
	t.Cleanup(func() { keychainBackend = old })
	calls := 0
	keychainBackend = func(context.Context, keychainOperation, string, string, string) (string, KeychainState, error) {
		calls++
		return "private", KeychainPresent, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := KeychainStore("com.zenloop.api-keys").Authorize(ctx, "anthropic"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation identity lost: %v", err)
	}
	if err := KeychainStore("com.zenloop.api-keys").Authorize(nil, "anthropic"); err == nil {
		t.Fatal("nil context accepted")
	}
	if err := KeychainStore("com.zenloop.api-keys").Authorize(t.Context(), "not/a/provider"); err == nil {
		t.Fatal("invalid provider accepted")
	}
	if calls != 0 {
		t.Fatal("invalid authorization accessed the store")
	}
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	keychainBackend = func(context.Context, keychainOperation, string, string, string) (string, KeychainState, error) {
		calls++
		cancel()
		return "private", KeychainPresent, nil
	}
	if err := KeychainStore("com.zenloop.api-keys").Authorize(ctx, "anthropic"); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("canceled approval continued: error=%v calls=%d", err, calls)
	}
}

func TestAuthorizeKeychainContextAndInvalidSecret(t *testing.T) {
	old := keychainBackend
	t.Cleanup(func() { keychainBackend = old })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	wantDeadline, _ := ctx.Deadline()
	keychainBackend = func(got context.Context, op keychainOperation, _, _, _ string) (string, KeychainState, error) {
		deadline, ok := got.Deadline()
		if op != keychainAuthorize || !ok || !deadline.Equal(wantDeadline) {
			t.Error("interactive approval was given an internal short deadline")
		}
		return "invalid\nsecret", KeychainPresent, nil
	}
	if err := KeychainStore("com.zenloop.api-keys").Authorize(ctx, "anthropic"); err == nil || strings.Contains(err.Error(), "invalid\nsecret") {
		t.Fatalf("invalid authorization secret: %v", err)
	}
	calls := 0
	keychainBackend = func(context.Context, keychainOperation, string, string, string) (string, KeychainState, error) {
		calls++
		if calls == 1 {
			return "private", KeychainPresent, nil
		}
		return "", KeychainPresent, nil
	}
	if err := KeychainStore("com.zenloop.api-keys").Authorize(ctx, "anthropic"); err == nil || calls != 2 {
		t.Fatalf("invalid verification secret accepted: error=%v calls=%d", err, calls)
	}
}

func TestKeychainErrorIsSafeAndDiscoverable(t *testing.T) {
	old := keychainBackend
	t.Cleanup(func() { keychainBackend = old })
	for _, state := range []KeychainState{KeychainMissing, KeychainLocked, KeychainDenied, KeychainUnavailable} {
		keychainBackend = func(context.Context, keychainOperation, string, string, string) (string, KeychainState, error) {
			return "", state, nil
		}
		_, err := (Config{Source: Keychain, Store: KeychainStore("com.zenloop.api-keys")}).Resolve(t.Context(), "anthropic")
		var got *KeychainError
		if !errors.As(err, &got) || got.State != state {
			t.Fatalf("typed state lost: %v", err)
		}
	}
	unknown := &KeychainError{State: "PRIVATE-STATE"}
	if strings.Contains(unknown.Error(), "PRIVATE") || !strings.Contains(unknown.Error(), "unavailable") {
		t.Fatal("unknown state was printed")
	}
	keychainBackend = func(context.Context, keychainOperation, string, string, string) (string, KeychainState, error) {
		return "private", "PRIVATE-STATE", errors.New("PRIVATE-BACKEND")
	}
	_, err := (Config{Source: Keychain, Store: KeychainStore("com.zenloop.api-keys")}).Resolve(t.Context(), "anthropic")
	if err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("backend failure was exposed")
	}
}
