package main

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/experiments/pagination"
)

func TestProductionReadKeepsNativeOutputAndSameEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "input")
	if err := os.WriteFile(path, []byte(strings.Repeat("hit\n", 4001)), 0600); err != nil {
		t.Fatal(err)
	}
	var digests []string
	for _, strategy := range []string{"production-lines", "production"} {
		tr := &tracker{engine: pagination.New(strategy), query: pagination.Query{Kind: "read", Path: path, Limit: 2000, MaxBytes: 1 << 20}, hash: sha256.New()}
		if err := tr.configureProduction(strategy); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tr.close() })
		for i := 0; i < 3; i++ {
			page, err := tr.next(t.Context(), tr.last.NextCursor)
			if err != nil {
				t.Fatal(err)
			}
			first := i*2000 + 1
			if len(page.Entries) == 0 || page.Entries[0].Line != first || page.Entries[0].Path != path || page.Entries[0].Text != "hit" {
				t.Fatalf("page%d: %+v", i, page)
			}
			var native map[string]json.RawMessage
			if err := json.Unmarshal(tr.lastRaw, &native); err != nil {
				t.Fatal(err)
			}
			if native["text"] == nil || native["entries"] != nil {
				t.Fatalf("projected output sent instead of production result: %s", tr.lastRaw)
			}
			if i < 2 && page.NextCursor == "" {
				t.Fatal("missing continuation")
			}
		}
		if tr.last.NextCursor != "" || tr.result.Entries != 4001 {
			t.Fatal("incorrect completion")
		}
		digests = append(digests, string(tr.hash.Sum(nil)))
	}
	if digests[0] != digests[1] {
		t.Fatal("manual and cursor read differ")
	}
}
func TestProductionSearchKeepsNativeOutput(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("hit\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tr := &tracker{engine: pagination.New("production"), query: pagination.Query{Kind: "search", Path: dir, Pattern: "hit", Mode: "content", Limit: 1, MaxBytes: 65536}, hash: sha256.New()}
	if err := tr.configureProduction("production"); err != nil {
		t.Fatal(err)
	}
	defer tr.close()
	for _, path := range []string{"a", "b"} {
		page, err := tr.next(t.Context(), tr.last.NextCursor)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Entries) != 1 || page.Entries[0].Path != path {
			t.Fatalf("page: %+v", page)
		}
		var out map[string]json.RawMessage
		json.Unmarshal(tr.lastRaw, &out)
		if out["matches"] == nil || out["entries"] != nil {
			t.Fatal("production result projected")
		}
	}
	if tr.last.NextCursor != "" {
		t.Fatal("did not finish")
	}
}

func TestProductionHTTPRejectsProjectedToolData(t *testing.T) {
	tr := &tracker{result: agentResult{Pages: 1, ModelCalls: 1}, last: pagination.Page{Entries: []pagination.Entry{{Path: "a", Line: 1, Text: "hit"}}}, lastRaw: json.RawMessage(`{"mode":"content","matches":[{"path":"a","line":1,"text":"hit"}],"truncated":false,"next_cursor":null,"skipped_binary":0,"skipped_large":0}`)}
	envelope, _ := json.Marshal(map[string]any{"data": tr.last, "error": nil})
	body, _ := json.Marshal(map[string]any{"input": []any{map[string]any{"type": "function_call_output", "output": string(envelope)}}})
	response := httptest.NewRecorder()
	tr.serve(response, httptest.NewRequest("POST", "/responses", strings.NewReader(string(body))))
	if response.Code != http.StatusBadRequest || tr.result.ModelCalls != 1 {
		t.Fatalf("projected production data accepted: %d", response.Code)
	}
}
