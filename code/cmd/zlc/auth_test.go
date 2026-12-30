package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/internal/testfixture"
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

func projectCredentialFixture(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(testfixture.RootYAML(content)), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestProxyStatusReportsOnlyGatewayMetadata(t *testing.T) {
	fakeAuthKeychain(t)
	t.Setenv("ZENLOOP_TEST_PROXY_TOKEN", "private-gateway-sentinel")
	t.Setenv("OPENAI_API_KEY", "private-upstream-sentinel")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	for _, tc := range []struct{ name, auth, state, reference string }{
		{"env", "source: env, variable: ZENLOOP_TEST_PROXY_TOKEN", "set", "ZENLOOP_TEST_PROXY_TOKEN"},
		{"keychain", "source: keychain", "locked", "com.zenloop.api-keys/proxy"},
		{"none", "source: none", "disabled", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inspections := 0
			authInspectKeychain = func(_ context.Context, account string) (credential.KeychainState, error) {
				inspections++
				if account != "proxy" {
					t.Errorf("inspected upstream account %q", account)
				}
				return credential.KeychainLocked, nil
			}
			dir := projectCredentialFixture(t, fmt.Sprintf("clients: {openai: {provider: openai, connection: {gateway: {credential: {%s}, url: %q}}}}\n", tc.auth, server.URL+"/openai/v1"))
			var out, stderr bytes.Buffer
			if err := runAuthStatus(t.Context(), []string{"--cwd", dir, "--json"}, &out, &stderr); err != nil {
				t.Fatal(err)
			}
			var statuses []api.CredentialStatus
			if err := json.Unmarshal(out.Bytes(), &statuses); err != nil {
				t.Fatal(err)
			}
			if len(statuses) != 1 {
				t.Fatalf("statuses=%+v", statuses)
			}
			got := statuses[0]
			if got.Provider != "openai" || got.Source != "gateway" || got.Route != server.URL+"/openai/v1" || got.Auth != tc.name || got.State != tc.state || got.Reference != tc.reference {
				t.Fatalf("status=%+v", got)
			}
			expectedInspections := 0
			if tc.name == "keychain" {
				expectedInspections = 1
			}
			if inspections != expectedInspections {
				t.Fatalf("inspections=%d", inspections)
			}
			if strings.Contains(out.String()+stderr.String(), "sentinel") {
				t.Fatal("credential disclosed")
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatal("status contacted gateway")
	}
}

func TestRetiredCredentialFileFlagRejected(t *testing.T) {
	for _, args := range [][]string{{"--credentials-file=retired"}, {"auth", "status", "--credentials-file=retired"}} {
		var out bytes.Buffer
		if err := run(t.Context(), args, strings.NewReader(""), &out, &out); err == nil {
			t.Fatal("retired flag accepted")
		}
	}
	fakeAuthKeychain(t)
	t.Setenv("ZENLOOP_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "does-not-exist"))
	dir := projectCredentialFixture(t, "clients: {openai: {provider: openai, connection: {credential: {source: keychain}}}}\n")
	var out bytes.Buffer
	if err := runAuthStatus(t.Context(), []string{"--cwd", dir}, &out, &out); err != nil {
		t.Fatal(err)
	}
}

func TestProxyAuthLifecycle(t *testing.T) {
	entries := fakeAuthKeychain(t)
	saved := authAuthorizeKeychain
	t.Cleanup(func() { authAuthorizeKeychain = saved })
	authorized := false
	authAuthorizeKeychain = func(_ context.Context, account string) error {
		if account != "proxy" {
			t.Fatalf("account=%s", account)
		}
		authorized = true
		return nil
	}
	var out bytes.Buffer
	if err := runAuth(t.Context(), []string{"login", "proxy", "--stdin"}, strings.NewReader("proxy-secret"), &out, &out); err != nil {
		t.Fatal(err)
	}
	if entries["proxy"] != "proxy-secret" {
		t.Fatal("proxy entry not stored")
	}
	if err := runAuth(t.Context(), []string{"authorize", "proxy"}, failingAuthReader{}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !authorized {
		t.Fatal("proxy not authorized")
	}
	if err := runAuth(t.Context(), []string{"logout", "proxy"}, failingAuthReader{}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if _, ok := entries["proxy"]; ok {
		t.Fatal("proxy entry remains")
	}
	if entries["openai"] != "old-key" || strings.Contains(out.String(), "proxy-secret") {
		t.Fatal("upstream modified or secret disclosed")
	}
}

func TestCLIProxyRejectsBaseURLOverride(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	dir := projectCredentialFixture(t, fmt.Sprintf("clients: {openai: {provider: openai, connection: {gateway: {credential: {source: none}, url: %q}}}}\nmodel: {client: openai, id: fake}\n", server.URL+"/v1"))
	var out bytes.Buffer
	err := run(t.Context(), []string{"--cwd", dir, "--base-url", server.URL + "/v1", "--prompt", "hello"}, strings.NewReader(""), &out, &out)
	if err == nil || !strings.Contains(err.Error(), "base") {
		t.Fatalf("override result=%v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("invalid override contacted endpoint")
	}
}

func TestMCPAuthUsesEndpointBoundKeychainEntry(t *testing.T) {
	entries := fakeAuthKeychain(t)
	savedAuthorize := authAuthorizeKeychain
	t.Cleanup(func() { authAuthorizeKeychain = savedAuthorize })
	var authorized string
	authAuthorizeKeychain = func(_ context.Context, account string) error {
		authorized = account
		return nil
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(endpoint string) {
		t.Helper()
		text := "mcp:\n  servers:\n    issues:\n      url: " + endpoint + "\n      credential: {source: keychain}\n    support:\n      url: " + endpoint + "\n      credential: {source: keychain}\n"
		if err := os.WriteFile(filepath.Join(dir, ".zenloop", "config.yaml"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	run := func(action, target, token string, extra ...string) {
		t.Helper()
		args := append([]string{action, target, "--cwd", dir}, extra...)
		if err := runAuth(t.Context(), args, strings.NewReader(token), &out, &out); err != nil {
			t.Fatal(err)
		}
	}
	write("https://gateway.example.test/mcp")
	run("login", "mcp:issues", "mcp-test-secret", "--stdin")
	run("authorize", "mcp:issues", "")
	account := authorized
	if entries[account] != "mcp-test-secret" {
		t.Fatal("login and authorize used different accounts")
	}
	write("https://GATEWAY.example.test:443/mcp")
	run("authorize", "mcp:issues", "")
	if authorized != account {
		t.Fatal("equivalent endpoint used a different keychain account")
	}
	run("authorize", "mcp:support", "")
	if authorized == account {
		t.Fatal("two server names share a keychain account")
	}
	write("https://gateway.example.test/changed")
	run("authorize", "mcp:issues", "")
	if authorized == account {
		t.Fatal("endpoint change reused the old account")
	}
	run("logout", "mcp:issues", "")
	if entries[account] != "mcp-test-secret" {
		t.Fatal("logout for another endpoint removed the first credential")
	}
	write("https://gateway.example.test/mcp")
	run("logout", "mcp:issues", "")
	if _, exists := entries[account]; exists {
		t.Fatal("logout did not remove the intended entry")
	}
	if strings.Contains(out.String(), "mcp-test-secret") {
		t.Fatal("credential printed")
	}
}
