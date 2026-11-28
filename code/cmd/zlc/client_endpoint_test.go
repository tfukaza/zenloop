package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/code"
)

func TestCLIClientEndpointOverride(t *testing.T) {
	compiled := false
	for _, p := range code.Providers() {
		compiled = compiled || p == "openai"
	}
	if !compiled {
		t.Skip("OpenAI not compiled")
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/custom/responses" || r.Header.Get("Authorization") != "Bearer test" {
			t.Error("wrong client endpoint or authentication")
		}
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("OPENAI_API_KEY", "test")
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "compaction: {enabled: false}\n")
	var out, stderr bytes.Buffer
	err := run(t.Context(), []string{"--cwd", dir, "--client", "openai", "--model", "test", "--base-url", server.URL + "/custom", "--tool", "", "--prompt", "hello"}, bytes.NewReader(nil), &out, &stderr)
	if err != nil || calls.Load() != 1 {
		t.Fatalf("override: %v calls=%d", err, calls.Load())
	}
}
