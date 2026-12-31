package transcript

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type transcriptRecord struct {
	Version   int    `json:"version"`
	SessionID string `json:"session_id"`
	AgentID   string `json:"agent_id"`
	Kind      string `json:"kind"`
}

func TestTranscriptBuffersUntilFlush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	log := New(file.Name(), file)
	for i := range 100 {
		if err := log.Write(transcriptRecord{Version: 1, SessionID: "session", AgentID: fmt.Sprint(i), Kind: "created"}); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 0 {
		t.Fatalf("records escaped buffer: %d bytes", len(before))
	}
	if err := log.Flush(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(after), "\n"); got != 100 {
		t.Fatalf("records=%d", got)
	}
	decoder := json.NewDecoder(strings.NewReader(string(after)))
	for i := range 100 {
		var record transcriptRecord
		if err := decoder.Decode(&record); err != nil || record.Version != 1 || record.SessionID != "session" || record.AgentID != fmt.Sprint(i) || record.Kind != "created" {
			t.Fatalf("record %d: %+v %v", i, record, err)
		}
	}
	if err := decoder.Decode(new(transcriptRecord)); err != io.EOF {
		t.Fatalf("extra record: %v", err)
	}
	if err := log.Flush(); err != nil {
		t.Fatal(err)
	}
	final, err := os.ReadFile(path)
	if err != nil || string(final) != string(after) {
		t.Fatalf("flush duplicated records: %v", err)
	}
}

func TestTranscriptFlushFailureIsSticky(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "transcript"))
	if err != nil {
		t.Fatal(err)
	}
	log := New(file.Name(), file)
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := log.Write(transcriptRecord{Version: 1}); err != nil {
		t.Fatalf("small write should be buffered: %v", err)
	}
	failure := log.Flush()
	if !errors.Is(failure, os.ErrClosed) {
		t.Fatalf("flush error: %v", failure)
	}
	if err := log.Write(transcriptRecord{Version: 1}); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("write lost failure: %v", err)
	}
	if err := log.Flush(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("flush lost failure: %v", err)
	}
}
