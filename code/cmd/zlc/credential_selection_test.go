package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/tfukaza/zenloop/code/api"
	"os"
	"path/filepath"
	"testing"

	"github.com/tfukaza/zenloop/code/internal/testfixture"

	"github.com/tfukaza/zenloop/sdk/credential"
)

func TestStatusProjectCredentialSelection(t *testing.T) {
	fakeAuthKeychain(t)
	t.Setenv("OPENAI_API_KEY", "ambient-sentinel")
	t.Setenv("STATUS_CUSTOM_KEY", "private-sentinel")
	t.Setenv("STATUS_EMPTY_KEY", "")
	t.Setenv("STATUS_MISSING_KEY", "")
	if err := os.Unsetenv("STATUS_MISSING_KEY"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, config, source, reference, state string }{
		{"custom", "source: env, variable: STATUS_CUSTOM_KEY", "env", "STATUS_CUSTOM_KEY", "set"},
		{"empty", "source: env, variable: STATUS_EMPTY_KEY", "env", "STATUS_EMPTY_KEY", "set"},
		{"missing", "source: env, variable: STATUS_MISSING_KEY", "env", "STATUS_MISSING_KEY", "missing"},
		{"keychain", "source: keychain", "keychain", "com.zenloop.api-keys/openai", "locked"},
		{"default environment", "source: env", "env", "OPENAI_API_KEY", "set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(testfixture.RootYAML("clients: {openai: {provider: openai, connection: {credential: {"+tc.config+"}}}}\n")), 0600); err != nil {
				t.Fatal(err)
			}
			inspected := false
			authInspectKeychain = func(_ context.Context, p string) (credential.KeychainState, error) {
				if p == "openai" {
					inspected = true
				}
				return credential.KeychainLocked, nil
			}
			var out, stderr bytes.Buffer
			if err := runAuthStatus(t.Context(), []string{"--cwd", dir, "--json"}, &out, &stderr); err != nil {
				t.Fatal(err)
			}
			var entries []api.CredentialStatus
			if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, entry := range entries {
				if entry.Provider == "openai" {
					found = true
					if entry.Source != tc.source || entry.Reference != tc.reference || entry.State != tc.state {
						t.Fatalf("status=%+v", entry)
					}
				}
			}
			if !found || inspected != (tc.source == "keychain") {
				t.Fatal("incorrect selection or keychain inspection")
			}
			if bytes.Contains(out.Bytes(), []byte("sentinel")) {
				t.Fatal("credential value leaked")
			}
		})
	}
}
