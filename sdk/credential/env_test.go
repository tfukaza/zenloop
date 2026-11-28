package credential

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func unsetEnv(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
}

func TestEnvironmentVariables(t *testing.T) {
	for provider, want := range map[string][]string{"openai": {"OPENAI_API_KEY"}, "anthropic": {"ANTHROPIC_API_KEY"}, "google": {"GOOGLE_API_KEY", "GEMINI_API_KEY"}, "inception": {"INCEPTION_API_KEY"}, "openrouter": {"OPENROUTER_API_KEY"}, "typesafe": {"TYPESAFE_API_KEY"}, "unknown": nil} {
		got := EnvironmentVariables(provider)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s names=%v want %v", provider, got, want)
		}
		if len(got) > 0 {
			got[0] = "changed"
			if !reflect.DeepEqual(EnvironmentVariables(provider), want) {
				t.Fatal("names share mutable state")
			}
		}
	}
}

func TestDefaultEnvironmentWithoutKeychain(t *testing.T) {
	old := keychainBackend
	t.Cleanup(func() { keychainBackend = old })
	reads := 0
	keychainBackend = func(_ context.Context, op keychainOperation, _, provider, key string) (string, KeychainState, error) {
		reads++
		if op != keychainRead || provider != "google" {
			t.Error("unexpected backend call")
		}
		return "stored-key", KeychainPresent, nil
	}
	unsetEnv(t, "GOOGLE_API_KEY")
	unsetEnv(t, "GEMINI_API_KEY")
	source := func(ctx context.Context) (string, error) { return (Config{Source: Environment}).Resolve(ctx, "google") }
	if reads != 0 {
		t.Fatal("construction reads keychain")
	}
	for _, key := range []string{"first", "second"} {
		t.Setenv("GEMINI_API_KEY", key)
		got, err := source(t.Context())
		if err != nil || got != key {
			t.Fatalf("secondary env: %q %v", got, err)
		}
	}
	t.Setenv("GOOGLE_API_KEY", "primary")
	if got, err := source(t.Context()); err != nil || got != "primary" {
		t.Fatalf("primary env: %q %v", got, err)
	}
	for _, bad := range []string{"", "  ", "sentinel\nsecret", "sentinel\x01secret", strings.Repeat("x", MaxBytes+1)} {
		t.Setenv("GOOGLE_API_KEY", bad)
		if got, err := source(t.Context()); err == nil || got != "" || strings.Contains(err.Error(), "sentinel") {
			t.Fatal("invalid primary accepted or disclosed")
		}
	}
	if reads != 0 {
		t.Fatal("environment selection fell back")
	}
	unsetEnv(t, "GOOGLE_API_KEY")
	unsetEnv(t, "GEMINI_API_KEY")
	if got, err := source(t.Context()); err == nil || got != "" || reads != 0 {
		t.Fatalf("unexpected keychain fallback: %q %v reads=%d", got, err, reads)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := source(ctx); !errors.Is(err, context.Canceled) || reads != 0 {
		t.Fatalf("cancellation: %v reads=%d", err, reads)
	}
	if _, err := source(nil); err == nil || reads != 0 {
		t.Fatal("nil context used backend")
	}
}

func TestEnv(t *testing.T) {
	const name = "ZENLOOP_TEST_CREDENTIAL"
	unsetEnv(t, name)
	source := func(ctx context.Context) (string, error) {
		return (Config{Source: Environment, Variable: name}).Resolve(ctx, "openai")
	}
	if _, err := source(t.Context()); err == nil {
		t.Fatal("missing env succeeded")
	}
	t.Setenv(name, "  secret-key\n")
	if got, err := source(t.Context()); err != nil || got != "secret-key" {
		t.Fatalf("trim: %q %v", got, err)
	}
	for _, name := range []string{"a=b", "PRIVATE\nNAME", "1INVALID"} {
		if _, err := (Config{Source: Environment, Variable: name}).Resolve(t.Context(), "openai"); err == nil || strings.Contains(err.Error(), "PRIVATE") {
			t.Fatal("invalid name accepted or disclosed")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := source(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := source(nil); err == nil {
		t.Fatal("nil context accepted")
	}
}

func TestExplicitKeychainAccountIgnoresEnvironment(t *testing.T) {
	old := keychainBackend
	t.Cleanup(func() { keychainBackend = old })
	reads := 0
	keychainBackend = func(_ context.Context, op keychainOperation, _, account, key string) (string, KeychainState, error) {
		reads++
		if op != keychainRead || account != "proxy" {
			t.Error("wrong keychain operation or account")
		}
		return "gateway-only", KeychainPresent, nil
	}
	t.Setenv("OPENAI_API_KEY", "upstream-sentinel")
	got, err := (Config{Source: Keychain, Store: KeychainStore("com.zenloop.api-keys")}).Resolve(t.Context(), "proxy")
	if err != nil || got != "gateway-only" || reads != 1 {
		t.Fatalf("proxy account lookup: %v reads=%d", err, reads)
	}
}

func TestEnvironmentEmptyVariableUsesProviderDefaults(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "standard")
	got, err := (Config{Source: Environment}).Resolve(t.Context(), "openai")
	if err != nil || got != "standard" {
		t.Fatalf("default env: %q %v", got, err)
	}
}
