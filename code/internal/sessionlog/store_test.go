//go:build darwin || linux || dragonfly || freebsd || netbsd || openbsd || solaris

package sessionlog

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func openTestStore(t *testing.T, project string) *Store {
	t.Helper()
	store, err := Open(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func TestStoreLocksCanonicalProject(t *testing.T) {
	if project := os.Getenv("ZENLOOP_LOCK_TEST_PROJECT"); project != "" {
		store, err := Open(project)
		if !errors.Is(err, ErrBusy) {
			if store != nil {
				store.Close()
			}
			t.Fatalf("competing open error = %v, want %v", err, ErrBusy)
		}
		return
	}
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	project := t.TempDir()
	store := openTestStore(t, project)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStoreLocksCanonicalProject$")
	cmd.Env = append(os.Environ(), "ZENLOOP_LOCK_TEST_PROJECT="+alias)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("competing process: %v\n%s", err, out)
	}
	other := openTestStore(t, t.TempDir())
	if store.dir == other.dir {
		t.Fatal("distinct projects share one session directory")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openTestStore(t, alias)
	if reopened.dir != store.dir {
		t.Fatal("alias opened a different session directory")
	}
}

func TestJournalReadsCommittedRecordsAndRepairsTornTail(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	project := t.TempDir()
	store := openTestStore(t, project)
	id := "session-1"
	first := json.RawMessage(`{"kind":"born","text":"a\nb"}`)
	second := json.RawMessage(`{"kind":"tool","data":"` + strings.Repeat("b", 96<<10) + `"}`)
	third := json.RawMessage(`{"kind":"finished"}`)
	if err := store.Create(id, first); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(id, second); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate create: %v", err)
	}
	if err := store.Append(id, second); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.dir, id+suffix)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("journal permissions: %v, %v", info, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	appendRaw(t, path, `{"unfinished":`)
	store = openTestStore(t, project)
	assertRecords(t, store, id, first, second)
	if err := store.Append(id, third); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	assertRecords(t, openTestStore(t, project), id, first, second, third)
}

func TestJournalRejectsCompleteCorruptionAndUnknownVersion(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	store := openTestStore(t, t.TempDir())
	payload := json.RawMessage(`{"kind":"created"}`)
	if err := store.Create("bad", payload); err != nil {
		t.Fatal(err)
	}
	appendRaw(t, filepath.Join(store.dir, "bad.jsonl"), "broken\n")
	raw := []byte("{\"version\":2,\"id\":\"newer\",\"payload\":{}}\n")
	if err := os.WriteFile(filepath.Join(store.dir, "newer.jsonl"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ id, problem string }{
		{"bad", "malformed"},
		{"newer", "unsupported"},
	} {
		if _, err := store.Read(test.id); err == nil || !strings.Contains(err.Error(), test.problem) {
			t.Errorf("read %s error = %v, want %s", test.id, err, test.problem)
		}
		if err := store.Append(test.id, payload); err == nil || !strings.Contains(err.Error(), test.problem) {
			t.Errorf("append %s error = %v, want %s", test.id, err, test.problem)
		}
	}
}

func TestListReturnsOnlyPublishedSessions(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	store := openTestStore(t, t.TempDir())
	for _, id := range []string{"b", "a"} {
		if err := store.Create(id, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(store.dir, ".session-temp"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(store.dir, "directory.jsonl"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.jsonl", filepath.Join(store.dir, "symlink.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := store.Create("../bad", json.RawMessage(`{}`)); err == nil {
		t.Fatal("created invalid session ID")
	}
	got, err := store.List()
	if err != nil || !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("list = %v, %v", got, err)
	}
}

func TestAppendOpenFailureKeepsCommittedRecords(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	store := openTestStore(t, t.TempDir())
	first := json.RawMessage(`{"kind":"created"}`)
	second := json.RawMessage(`{"kind":"done"}`)
	if err := store.Create("a", first); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.dir, "a.jsonl")
	held := filepath.Join(store.dir, ".held")
	if err := os.Rename(path, held); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := store.Append("a", second); err == nil {
		t.Fatal("append reported success without a writable journal")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(held, path); err != nil {
		t.Fatal(err)
	}
	assertRecords(t, store, "a", first)
	if err := store.Append("a", second); err != nil {
		t.Fatal(err)
	}
	assertRecords(t, store, "a", first, second)
}

func appendRaw(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(text)
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
}

func assertRecords(t *testing.T, store *Store, id string, want ...json.RawMessage) {
	t.Helper()
	got, err := store.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("read %d records, want %d", len(got), len(want))
	}
	for i := range want {
		if string(got[i]) != string(want[i]) {
			t.Errorf("record %d content differed, got %d bytes, want %d bytes", i, len(got[i]), len(want[i]))
		}
	}
}
