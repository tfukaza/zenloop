package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestRepositoryTool(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1) }))
	defer target.Close()
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		wantError bool
	}{
		{"metadata", 200, `{"full_name":"fixture/private","description":"Synthetic private repository","private":true,"default_branch":"main","ignored":"value"}`, false},
		{"unauthorized", 401, "UPSTREAM_SECRET", true},
		{"redirect", 302, "", true},
		{"malformed", 200, "invalid", true},
		{"oversized", 200, strings.Repeat("x", (1<<20)+1), true},
		{"other-repository", 200, `{"full_name":"other/private","default_branch":"main"}`, true},
		{"public-repository", 200, `{"full_name":"fixture/private","private":false,"default_branch":"main"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/github/repos/fixture/private" || r.Header.Get("Authorization") != "Bearer gateway-token" || r.Header.Get("Accept") != "application/vnd.github+json" || r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
					t.Error("unexpected gateway request")
				}
				w.Header().Set("Location", target.URL)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			toolDef, err := repositoryTool(server.URL+"/github/repos/fixture/private", "fixture/private", "gateway-token", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			data, err := toolDef.Execute(tool.Context{Context: context.Background()}, json.RawMessage(`{}`))
			if (err != nil) != tc.wantError {
				t.Fatalf("error = %v", err)
			}
			if err != nil {
				if strings.Contains(err.Error(), "UPSTREAM_SECRET") {
					t.Fatal("echoed upstream error body")
				}
				return
			}
			var got map[string]any
			if err := json.Unmarshal(data.Data, &got); err != nil {
				t.Fatal(err)
			}
			if len(got) != 4 || got["full_name"] != "fixture/private" || got["private"] != true || got["default_branch"] != "main" || got["description"] != "Synthetic private repository" {
				t.Fatalf("metadata = %v", data)
			}
		})
	}
	if redirected.Load() != 0 {
		t.Fatal("followed a redirect")
	}
}

func TestRepositoryToolNativeEndpoint(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/fixture/private" || r.Header.Get("Authorization") != "Bearer placeholder" {
			t.Error("unexpected native request")
		}
		_, _ = w.Write([]byte(`{"full_name":"fixture/private","private":true,"default_branch":"main"}`))
	}))
	defer server.Close()
	definition, err := repositoryTool(server.URL+"/repos/fixture/private", "fixture/private", "placeholder", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Execute(tool.Context{Context: context.Background()}, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryToolRejectsConfigurationAndArguments(t *testing.T) {
	for _, endpoint := range []string{"http://gateway/github/repos/fixture/private", "https://user:pass@gateway/github/repos/fixture/private", "https://gateway/anything", "https://gateway/github/repos/../private", "https://gateway/github/repos/fixture/private?x=1", "https://gateway/github/repos/fixture/private#x", "https://gateway/github/repos/fixture/%70rivate"} {
		if _, err := repositoryTool(endpoint, "fixture/private", "token", http.DefaultClient); err == nil {
			t.Fatalf("accepted %s", endpoint)
		}
	}
	for _, expected := range []string{"", "fixture", "fixture/..", "../private", "other/private", "fixture/private/extra"} {
		if _, err := repositoryTool("https://gateway/repos/fixture/private", expected, "token", http.DefaultClient); err == nil {
			t.Fatalf("accepted repository %q", expected)
		}
	}
	definition, err := repositoryTool("https://gateway/github/repos/fixture/private", "fixture/private", "token", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Execute(tool.Context{Context: context.Background()}, json.RawMessage(`{"url":"https://attacker"}`)); err == nil {
		t.Fatal("accepted arbitrary endpoint argument")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := definition.Execute(tool.Context{Context: ctx}, json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}
