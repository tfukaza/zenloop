package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/tfukaza/zenloop/code/api"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
)

func fakeAuthKeychain(t *testing.T) map[string]string {
	t.Helper()
	savedStore, savedDelete, savedInspect := authStoreKeychain, authDeleteKeychain, authInspectKeychain
	t.Cleanup(func() {
		authStoreKeychain, authDeleteKeychain, authInspectKeychain = savedStore, savedDelete, savedInspect
	})
	entries := map[string]string{"openai": "old-key", "anthropic": "other-key"}
	authStoreKeychain = func(ctx context.Context, provider, key string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries[provider] = key
		return nil
	}
	authDeleteKeychain = func(ctx context.Context, provider string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		delete(entries, provider)
		return nil
	}
	authInspectKeychain = func(ctx context.Context, provider string) (credential.KeychainState, error) {
		if err := ctx.Err(); err != nil {
			return credential.KeychainUnavailable, err
		}
		if _, ok := entries[provider]; ok {
			return credential.KeychainPresent, nil
		}
		return credential.KeychainMissing, nil
	}
	return entries
}

func TestAuthLoginAndLogout(t *testing.T) {
	entries := fakeAuthKeychain(t)
	var stdout, stderr bytes.Buffer
	if err := runAuth(t.Context(), []string{"login", "openai", "--stdin"}, strings.NewReader("new-private-key\n"), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if entries["openai"] != "new-private-key" || entries["anthropic"] != "other-key" {
		t.Fatal("login did not replace only selected entry")
	}
	if strings.Contains(stdout.String()+stderr.String(), "new-private-key") {
		t.Fatal("secret printed")
	}
	for i := 0; i < 2; i++ {
		if err := runAuth(t.Context(), []string{"logout", "openai"}, strings.NewReader(""), &stdout, &stderr); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := entries["openai"]; ok || entries["anthropic"] != "other-key" {
		t.Fatal("logout modified another provider")
	}
}

func TestAuthLoginRejectsInputWithoutWriting(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		input string
	}{
		{"empty", []string{"login", "openai", "--stdin"}, ""},
		{"multiline", []string{"login", "openai", "--stdin"}, "one\ntwo"},
		{"control", []string{"login", "openai", "--stdin"}, "one\x00two"},
		{"oversized", []string{"login", "openai", "--stdin"}, strings.Repeat("x", credential.MaxBytes+1)},
		{"implicit pipe", []string{"login", "openai"}, "private"},
		{"unknown provider", []string{"login", "unknown", "--stdin"}, "private"},
		{"key argument", []string{"login", "openai", "private"}, "private"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries := fakeAuthKeychain(t)
			var out bytes.Buffer
			if err := runAuth(t.Context(), tc.args, strings.NewReader(tc.input), &out, &out); err == nil {
				t.Fatal("invalid input accepted")
			}
			if entries["openai"] != "old-key" || len(entries) != 2 {
				t.Fatal("invalid input changed saved credentials")
			}
			if strings.Contains(out.String(), "private") {
				t.Fatal("secret printed")
			}
		})
	}
	entries := fakeAuthKeychain(t)
	var out bytes.Buffer
	key := strings.Repeat("x", credential.MaxBytes)
	if err := runAuth(t.Context(), []string{"login", "openai", "--stdin"}, strings.NewReader(key), &out, &out); err != nil || entries["openai"] != key {
		t.Fatalf("exact-size input rejected: %v", err)
	}
}

type failingAuthReader struct{}

func (failingAuthReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func TestAuthLoginCancellationAndReadFailure(t *testing.T) {
	entries := fakeAuthKeychain(t)
	var out bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := runAuth(ctx, []string{"login", "openai", "--stdin"}, strings.NewReader("private"), &out, &out)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
	if err := runAuth(t.Context(), []string{"login", "openai", "--stdin"}, failingAuthReader{}, &out, &out); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("reader error ignored")
	}
	if entries["openai"] != "old-key" {
		t.Fatal("failed read changed saved key")
	}
}

func TestAuthLoginDirectoryInputReturnsError(t *testing.T) {
	entries := fakeAuthKeychain(t)
	input, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	var out bytes.Buffer
	if err := runAuth(t.Context(), []string{"login", "openai", "--stdin"}, input, &out, &out); err == nil {
		t.Fatal("directory stdin accepted")
	}
	if entries["openai"] != "old-key" {
		t.Fatal("failed read changed saved key")
	}
}

func TestAuthStatusReportsMetadataStates(t *testing.T) {
	fakeAuthKeychain(t)
	var config strings.Builder
	config.WriteString("clients:\n")
	for _, name := range providerNames() {
		config.WriteString("  " + name + ": {provider: " + name + ", connection: {credential: {source: keychain}}}\n")
	}
	dir := projectCredentialFixture(t, config.String())
	states := []credential.KeychainState{credential.KeychainPresent, credential.KeychainMissing, credential.KeychainLocked, credential.KeychainUnavailable, credential.KeychainDenied}
	for _, state := range states {
		t.Run(string(state), func(t *testing.T) {
			inspections := 0
			authInspectKeychain = func(context.Context, string) (credential.KeychainState, error) { inspections++; return state, nil }
			var out bytes.Buffer
			if err := runAuth(t.Context(), []string{"status", "--json", "--cwd", dir}, strings.NewReader(""), &out, &out); err != nil {
				t.Fatal(err)
			}
			var entries []api.CredentialStatus
			if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
				t.Fatal(err)
			}
			if len(entries) != len(providerNames()) || inspections != len(entries) {
				t.Fatalf("metadata inspections=%d entries=%d", inspections, len(entries))
			}
			for _, entry := range entries {
				if entry.State != string(state) || entry.Source != "keychain" {
					t.Fatalf("unexpected metadata status: %+v", entry)
				}
			}
		})
	}
}
