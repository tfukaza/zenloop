package credential

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestKeychainLifecycleAndMetadata(t *testing.T) {
	old := keychainBackend
	t.Cleanup(func() { keychainBackend = old })
	values := map[string]string{}
	reads := 0
	keychainBackend = func(ctx context.Context, op keychainOperation, provider, key string) (string, KeychainState, error) {
		switch op {
		case keychainRead:
			reads++
			if values[provider] == "" {
				return "", KeychainMissing, nil
			}
			return values[provider], KeychainPresent, nil
		case keychainStore:
			values[provider] = key
		case keychainDelete:
			delete(values, provider)
		case keychainInspect:
			if values[provider] == "" {
				return "", KeychainMissing, nil
			}
		}
		return "", KeychainPresent, nil
	}
	source := func(ctx context.Context) (string, error) { return (Config{Source: Keychain}).Resolve(ctx, "openai") }
	if reads != 0 {
		t.Fatal("source construction reads keychain")
	}
	if state, err := InspectKeychain(t.Context(), "openai"); err != nil || state != KeychainMissing || reads != 0 {
		t.Fatalf("missing metadata: %s %v", state, err)
	}
	for _, key := range []string{"key-A", "key-B"} {
		if err := StoreKeychain(t.Context(), "openai", key+"\n"); err != nil {
			t.Fatal(err)
		}
		if state, err := InspectKeychain(t.Context(), "openai"); err != nil || state != KeychainPresent {
			t.Fatalf("metadata: %s %v", state, err)
		}
		if got, err := source(t.Context()); err != nil || got != key {
			t.Fatalf("read: %q %v", got, err)
		}
	}
	if reads != 2 {
		t.Fatalf("reads=%d", reads)
	}
	if err := StoreKeychain(t.Context(), "anthropic", "other"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := DeleteKeychain(t.Context(), "openai"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := source(t.Context()); err == nil {
		t.Fatal("deleted key readable")
	}
	if got := values["anthropic"]; got != "other" {
		t.Fatal("deleted another provider")
	}
}

func TestKeychainErrorsAndCancellation(t *testing.T) {
	old := keychainBackend
	t.Cleanup(func() { keychainBackend = old })
	calls := 0
	state := KeychainLocked
	keychainBackend = func(context.Context, keychainOperation, string, string) (string, KeychainState, error) {
		calls++
		return "", state, nil
	}
	for _, s := range []KeychainState{KeychainLocked, KeychainUnavailable, KeychainDenied} {
		state = s
		if got, err := (Config{Source: Keychain}).Resolve(t.Context(), "openai"); got != "" || err == nil || !strings.Contains(err.Error(), string(s)) {
			t.Fatalf("state %s: %q %v", s, got, err)
		}
		if got, err := InspectKeychain(t.Context(), "openai"); got != s || err != nil {
			t.Fatalf("inspect state: %s %v", got, err)
		}
	}
	before := calls
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (Config{Source: Keychain}).Resolve(ctx, "openai"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if calls != before {
		t.Fatal("canceled call accessed backend")
	}
	for _, key := range []string{"", "a\nb", strings.Repeat("x", MaxBytes+1)} {
		if err := StoreKeychain(t.Context(), "openai", key); err == nil {
			t.Fatal("invalid key stored")
		}
	}
	if calls != before {
		t.Fatal("invalid key accessed backend")
	}
}
