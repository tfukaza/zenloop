package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
)

func TestAuthAuthorize(t *testing.T) {
	entries := fakeAuthKeychain(t)
	provider := providerNames()[0]
	old := authAuthorizeKeychain
	t.Cleanup(func() { authAuthorizeKeychain = old })
	calls := 0
	authAuthorizeKeychain = func(ctx context.Context, got string) error {
		calls++
		if got != provider || ctx != t.Context() {
			t.Error("authorization lost caller context or provider")
		}
		return nil
	}
	var out bytes.Buffer
	if err := runAuth(t.Context(), []string{"authorize", provider}, failingAuthReader{}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || entries["anthropic"] != "other-key" || entries["openai"] != "old-key" {
		t.Fatal("authorization did not verify only the selected entry")
	}
	if !strings.Contains(out.String(), provider) || strings.Contains(out.String(), "other-key") {
		t.Fatalf("unexpected authorization output: %s", out.String())
	}
	for _, args := range [][]string{
		{"authorize"}, {"authorize", "unknown"}, {"authorize", provider, "private"},
		{"authorize", provider, "--stdin"},
	} {
		if err := runAuth(t.Context(), args, failingAuthReader{}, &out, &out); err == nil {
			t.Fatalf("invalid authorization accepted: %v", args)
		}
	}
	if calls != 1 {
		t.Fatal("invalid arguments invoked authorization")
	}
}

func TestAuthAuthorizeFailureAndCancellation(t *testing.T) {
	provider := providerNames()[0]
	old := authAuthorizeKeychain
	t.Cleanup(func() { authAuthorizeKeychain = old })
	want := &credential.KeychainError{State: credential.KeychainDenied}
	calls := 0
	authAuthorizeKeychain = func(context.Context, string) error { calls++; return want }
	var out bytes.Buffer
	if err := runAuth(t.Context(), []string{"authorize", provider}, failingAuthReader{}, &out, &out); !errors.Is(err, want) {
		t.Fatalf("authorization error lost: %v", err)
	}
	if out.Len() != 0 {
		t.Fatal("failed authorization reported success")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := runAuth(ctx, []string{"authorize", provider}, failingAuthReader{}, &out, &out); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("canceled authorization invoked backend: %v", err)
	}
}
