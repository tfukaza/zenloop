//go:build zenloop_anthropic || zenloop_all

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeCount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/anthropic/v1/messages/count_tokens" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer count-token" {
			t.Error("unexpected count request")
		}
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Model != "claude-haiku-4-5" || len(body.Messages) != 1 || (len(body.Messages[0].Content) != 1 || body.Messages[0].Content[0].Type != "text" || body.Messages[0].Content[0].Text != "Count this deployment smoke request.") {
			t.Errorf("count body = %+v", body)
		}
		_, _ = w.Write([]byte(`{"input_tokens":17}`))
	}))
	defer server.Close()
	t.Setenv("ZENLOOP_PROXY_TOKEN", "count-token")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`session:
  clients:
    anthropic:
      provider: anthropic
      connection:
        gateway:
          url: %q
          credential: {source: env, variable: ZENLOOP_PROXY_TOKEN}
defaults:
  model: {client: anthropic, id: claude-haiku-4-5}
  tools: []
  skills: []
  subagents: []
  compaction: {enabled: false}
`, server.URL+"/anthropic")
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	if err := run(context.Background(), "count", dir, "", strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	var count struct {
		Known  bool
		Tokens int64
	}
	if err := json.Unmarshal([]byte(output.String()), &count); err != nil {
		t.Fatal(err)
	}
	if !count.Known || count.Tokens != 17 {
		t.Fatalf("count = %s", output.String())
	}
}
