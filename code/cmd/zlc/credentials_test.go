package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/code/api"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/code/internal/testfixture"

	"github.com/tfukaza/zenloop/sdk/credential"
)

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
