package pagination_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/experiments/pagination"
)

var strategies = []string{"rescan", "position", "live"}

func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, contents := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func engine(t *testing.T, strategy string) *pagination.Engine {
	t.Helper()
	e := pagination.New(strategy)
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	})
	return e
}

func pages(t *testing.T, e *pagination.Engine, q pagination.Query) []pagination.Entry {
	t.Helper()
	var entries []pagination.Entry
	cursor := ""
	for i := 0; i < 128; i++ {
		page, err := e.Next(t.Context(), q, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if q.Limit > 0 && len(page.Entries) > q.Limit {
			t.Fatalf("page exceeds entry limit: %+v", page)
		}
		if q.MaxBytes > 0 {
			data, err := json.Marshal(page)
			if err != nil {
				t.Fatal(err)
			}
			if len(data) > q.MaxBytes {
				t.Fatalf("page bytes %d exceed %d", len(data), q.MaxBytes)
			}
		}
		entries = append(entries, page.Entries...)
		if page.NextCursor == "" {
			return entries
		}
		if len(page.Entries) == 0 || page.NextCursor == cursor {
			t.Fatalf("nonprogressing page: %+v", page)
		}
		cursor = page.NextCursor
	}
	t.Fatal("pagination failed to reach EOF")
	return nil
}

func TestPagesMatchIndependentOrderedFixture(t *testing.T) {
	dir := fixture(t, map[string]string{"a/x": "hit hit\r\nnone\nhit", "a.go": "hit\n", "b": "none\n"})
	readPath := filepath.Join(dir, "a", "x")
	for _, strategy := range strategies {
		t.Run(strategy, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				q    pagination.Query
				want []pagination.Entry
			}{
				{"content", pagination.Query{Kind: "search", Path: dir, Pattern: "hit", Mode: "content"}, []pagination.Entry{{Path: "a/x", Line: 1, Text: "hit hit"}, {Path: "a/x", Line: 3, Text: "hit"}, {Path: "a.go", Line: 1, Text: "hit"}}},
				{"files", pagination.Query{Kind: "search", Path: dir, Pattern: "hit", Mode: "files"}, []pagination.Entry{{Path: "a/x"}, {Path: "a.go"}}},
				{"count", pagination.Query{Kind: "search", Path: dir, Pattern: "hit", Mode: "count"}, []pagination.Entry{{Path: "a/x", Count: 2}, {Path: "a.go", Count: 1}}},
				{"glob", pagination.Query{Kind: "glob", Path: dir, Pattern: "**/*"}, []pagination.Entry{{Path: "a/x"}, {Path: "a.go"}, {Path: "b"}}},
				{"read", pagination.Query{Kind: "read", Path: readPath}, []pagination.Entry{{Path: readPath, Line: 1, Text: "hit hit"}, {Path: readPath, Line: 2, Text: "none"}, {Path: readPath, Line: 3, Text: "hit"}}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					tc.q.Limit = 1
					tc.q.MaxBytes = 16 << 10
					got := pages(t, engine(t, strategy), tc.q)
					if !reflect.DeepEqual(got, tc.want) {
						t.Fatalf("entries: got %+v; want %+v", got, tc.want)
					}
				})
			}
		})
	}
}

func TestEmptyAndExactPageBoundaries(t *testing.T) {
	for _, strategy := range strategies {
		t.Run(strategy, func(t *testing.T) {
			dir := fixture(t, map[string]string{"a": "hit\nhit\n"})
			for _, tc := range []struct {
				q     pagination.Query
				count int
			}{
				{pagination.Query{Kind: "search", Path: dir, Pattern: "absent", Limit: 2}, 0},
				{pagination.Query{Kind: "search", Path: dir, Pattern: "hit", Limit: 2}, 2},
				{pagination.Query{Kind: "glob", Path: dir, Pattern: "absent", Limit: 1}, 0},
				{pagination.Query{Kind: "glob", Path: dir, Pattern: "*", Limit: 1}, 1},
				{pagination.Query{Kind: "read", Path: filepath.Join(dir, "a"), Limit: 2}, 2},
			} {
				page, err := engine(t, strategy).Next(t.Context(), tc.q, "")
				if err != nil {
					t.Fatal(err)
				}
				if len(page.Entries) != tc.count || page.NextCursor != "" {
					t.Fatalf("exact or empty page: %+v", page)
				}
			}
		})
	}
}

func TestSearchDiscardsEntireInvalidFile(t *testing.T) {
	dir := fixture(t, map[string]string{"a": "hit\n", "b-nul": "hit\n\x00", "c-utf8": "hit\n\xff", "d-large": "hit\n" + strings.Repeat("x", 65)})
	for _, strategy := range strategies {
		for _, mode := range []string{"content", "files", "count"} {
			t.Run(strategy+"/"+mode, func(t *testing.T) {
				q := pagination.Query{Kind: "search", Path: dir, Pattern: "hit", Mode: mode, Limit: 1, MaxFileBytes: 64}
				page, err := engine(t, strategy).Next(t.Context(), q, "")
				if err != nil {
					t.Fatal(err)
				}
				if len(page.Entries) != 1 || page.Entries[0].Path != "a" || page.NextCursor != "" || page.SkippedBinary != 2 || page.SkippedLarge != 1 {
					t.Fatalf("invalid file leaked or was miscounted: %+v", page)
				}
			})
		}
	}
}

func TestEscapedBytePagesAndUnreturnableEntry(t *testing.T) {
	text := strings.Repeat("日\"\\<&", 20)
	dir := fixture(t, map[string]string{"a": strings.Repeat(text+"\n", 5)})
	for _, strategy := range strategies {
		for _, kind := range []string{"search", "read"} {
			t.Run(strategy+"/"+kind, func(t *testing.T) {
				path := dir
				if kind == "read" {
					path = filepath.Join(dir, "a")
				}
				q := pagination.Query{Kind: kind, Path: path, Pattern: "日", Limit: 100, MaxBytes: 1200}
				got := pages(t, engine(t, strategy), q)
				if len(got) != 5 {
					t.Fatalf("lost byte-limited entries: %+v", got)
				}
				for i, entry := range got {
					if entry.Line != i+1 || entry.Text != text {
						t.Fatalf("entry %d: %+v", i, entry)
					}
				}
				q.MaxBytes = 300
				if _, err := engine(t, strategy).Next(t.Context(), q, ""); err == nil {
					t.Fatal("entry that cannot fit yielded a success/cursor")
				}
			})
		}
	}
}

func TestReadUTF8AndLineTerminators(t *testing.T) {
	text := strings.Repeat("x", 32767) + "日"
	dir := fixture(t, map[string]string{"a": text + "\r\n\r\né"})
	path := filepath.Join(dir, "a")
	for _, strategy := range strategies {
		t.Run(strategy, func(t *testing.T) {
			got := pages(t, engine(t, strategy), pagination.Query{Kind: "read", Path: path, Limit: 1})
			want := []pagination.Entry{{Path: path, Line: 1, Text: text}, {Path: path, Line: 2}, {Path: path, Line: 3, Text: "é"}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("read lost bytes/line boundaries: got %+v; want %+v", got, want)
			}
		})
	}
}

func TestReadValidatesOnlyReturnedLines(t *testing.T) {
	dir := fixture(t, map[string]string{"a": "one\n\xff\n"})
	q := pagination.Query{Kind: "read", Path: filepath.Join(dir, "a"), Limit: 1}
	for _, strategy := range strategies {
		t.Run(strategy, func(t *testing.T) {
			e := engine(t, strategy)
			first, err := e.Next(t.Context(), q, "")
			if err != nil || len(first.Entries) != 1 || first.Entries[0].Text != "one" || first.NextCursor == "" {
				t.Fatalf("unreturned invalid line prevented valid page: %+v %v", first, err)
			}
			if _, err := e.Next(t.Context(), q, first.NextCursor); err == nil {
				t.Fatal("returned invalid UTF-8 line accepted")
			}
		})
	}
}

func TestCursorBindingAndReplay(t *testing.T) {
	dir := fixture(t, map[string]string{"a": "hit\nhit\nhit\n"})
	for _, strategy := range strategies {
		t.Run(strategy, func(t *testing.T) {
			e := engine(t, strategy)
			q := pagination.Query{Kind: "search", Path: dir, Pattern: "hit", Limit: 1}
			first, err := e.Next(t.Context(), q, "")
			if err != nil || first.NextCursor == "" {
				t.Fatalf("first page: %+v %v", first, err)
			}
			for _, token := range []string{"?", "e30", strings.Repeat("x", 100000)} {
				if _, err := e.Next(t.Context(), q, token); err == nil {
					t.Fatal("malformed cursor accepted")
				}
			}
			for _, change := range []func(*pagination.Query){
				func(q *pagination.Query) { q.Pattern = "other" },
				func(q *pagination.Query) { q.Path = filepath.Join(dir, "a") },
				func(q *pagination.Query) { q.Mode = "files" },
				func(q *pagination.Query) { q.Limit = 2 },
				func(q *pagination.Query) { q.MaxBytes = 100000 },
				func(q *pagination.Query) { q.MaxFileBytes = 2048 },
			} {
				changed := q
				change(&changed)
				if _, err := e.Next(t.Context(), changed, first.NextCursor); err == nil {
					t.Fatalf("changed query accepted: %+v", changed)
				}
			}
			second, err := e.Next(t.Context(), q, first.NextCursor)
			if err != nil || len(second.Entries) != 1 || second.Entries[0].Line != 2 {
				t.Fatalf("binding failure consumed a valid cursor: %+v %v", second, err)
			}
			replayed, err := e.Next(t.Context(), q, first.NextCursor)
			if strategy == "live" {
				if err == nil {
					t.Fatal("live cursor was reusable")
				}
			} else if err != nil || !reflect.DeepEqual(replayed, second) {
				t.Fatalf("stateless cursor did not replay the page: %+v %v", replayed, err)
			} else {
				other, err := engine(t, strategy).Next(t.Context(), q, first.NextCursor)
				if err != nil || !reflect.DeepEqual(other, second) {
					t.Fatalf("stateless cursor depends on previous owner state: %+v %v", other, err)
				}
			}
		})
	}
}

func TestReadRejectsChangedContinuation(t *testing.T) {
	for _, strategy := range []string{"position", "live"} {
		t.Run(strategy, func(t *testing.T) {
			dir := fixture(t, map[string]string{"a": "one\ntwo\n"})
			q := pagination.Query{Kind: "read", Path: filepath.Join(dir, "a"), Limit: 1}
			e := engine(t, strategy)
			first, err := e.Next(t.Context(), q, "")
			if err != nil || first.NextCursor == "" {
				t.Fatalf("first page: %+v %v", first, err)
			}
			if err := os.WriteFile(q.Path, []byte("changed longer content\nsecond\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Next(t.Context(), q, first.NextCursor); err == nil {
				t.Fatal("stale read byte position accepted")
			}
		})
	}
}

func TestLiveCursorOwnershipConcurrencyAndCleanup(t *testing.T) {
	dir := fixture(t, map[string]string{"a": "hit\nhit\nhit\n"})
	q := pagination.Query{Kind: "search", Path: dir, Pattern: "hit", Limit: 1}
	e := engine(t, "live")
	first, err := e.Next(t.Context(), q, "")
	if err != nil || first.NextCursor == "" {
		t.Fatalf("first page: %+v %v", first, err)
	}
	if _, err := engine(t, "live").Next(t.Context(), q, first.NextCursor); err == nil {
		t.Fatal("cursor accepted by another owner")
	}
	start := make(chan struct{})
	type outcome struct {
		page pagination.Page
		err  error
	}
	outcomes := make(chan outcome, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			page, err := e.Next(t.Context(), q, first.NextCursor)
			outcomes <- outcome{page, err}
		}()
	}
	close(start)
	wg.Wait()
	close(outcomes)
	successes := 0
	for result := range outcomes {
		if result.err == nil {
			successes++
			if len(result.page.Entries) != 1 || result.page.Entries[0].Line != 2 {
				t.Fatalf("concurrent caller got the wrong page: %+v", result.page)
			}
		}
	}
	if successes != 1 {
		t.Fatalf("same live token succeeded %d times", successes)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	stats := e.Stats()
	if stats.ActiveCursors != 0 || stats.OpenFiles != 0 {
		t.Fatalf("Close retained cursor resources: %+v", stats)
	}
	if _, err := e.Next(t.Context(), q, ""); err == nil {
		t.Fatal("closed engine accepted a query")
	}
}

func TestCanceledContinuationAndIdleExpiryReleaseLiveState(t *testing.T) {
	dir := fixture(t, map[string]string{"a": "one\ntwo\nthree\n"})
	q := pagination.Query{Kind: "read", Path: filepath.Join(dir, "a"), Limit: 1}
	for _, action := range []string{"cancel", "expire"} {
		t.Run(action, func(t *testing.T) {
			e := engine(t, "live")
			first, err := e.Next(t.Context(), q, "")
			if err != nil || first.NextCursor == "" {
				t.Fatalf("first page: %+v %v", first, err)
			}
			if action == "cancel" {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				if _, err := e.Next(ctx, q, first.NextCursor); !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled continuation: %v", err)
				}
			} else {
				e.Expire(time.Now().Add(2 * time.Minute))
			}
			if stats := e.Stats(); stats.ActiveCursors != 0 || stats.OpenFiles != 0 {
				t.Fatalf("%s retained live resources: %+v", action, stats)
			}
			if _, err := e.Next(t.Context(), q, first.NextCursor); err == nil {
				t.Fatal("released cursor remained usable")
			}
		})
	}
}

func TestPositionContinuationSkipsEarlierFileContents(t *testing.T) {
	prefix := "hit\n" + strings.Repeat("ordinary\n", 12000)
	dir := fixture(t, map[string]string{"a": prefix, "b": "hit\n", "c": "hit\n"})
	q := pagination.Query{Kind: "search", Path: dir, Pattern: "hit", Limit: 1}
	for _, mode := range []string{"content", "files", "count"} {
		t.Run(mode, func(t *testing.T) {
			q.Mode = mode
			e := engine(t, "position")
			first, err := e.Next(t.Context(), q, "")
			if err != nil || first.NextCursor == "" {
				t.Fatalf("first page: %+v %v", first, err)
			}
			before := e.Stats()
			second, err := e.Next(t.Context(), q, first.NextCursor)
			if err != nil || len(second.Entries) != 1 || second.Entries[0].Path != "b" {
				t.Fatalf("second page: %+v %v", second, err)
			}
			if read := e.Stats().ReadBytes - before.ReadBytes; read >= int64(len(prefix)) {
				t.Fatalf("position continuation reread earlier file content: %d bytes", read)
			}
		})
	}
}

func TestLiveCursorLimitAndOwnerCleanup(t *testing.T) {
	dir := fixture(t, map[string]string{"a": "one\ntwo\nthree\n"})
	q := pagination.Query{Kind: "read", Path: filepath.Join(dir, "a"), Limit: 1}
	e := engine(t, "live")
	for range 16 {
		page, err := e.Next(t.Context(), q, "")
		if err != nil || page.NextCursor == "" {
			t.Fatalf("could not create supported live cursor: %+v %v", page, err)
		}
	}
	if _, err := e.Next(t.Context(), q, ""); err == nil {
		t.Fatal("unbounded live cursors accepted")
	}
	if stats := e.Stats(); stats.ActiveCursors != 16 {
		t.Fatalf("cursor-limit error changed active cursors: %+v", stats)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if stats := e.Stats(); stats.ActiveCursors != 0 || stats.OpenFiles != 0 {
		t.Fatalf("owner close leaked resources: %+v", stats)
	}
}

func TestSymlinkAliasesAndAncestorCycle(t *testing.T) {
	dir := fixture(t, map[string]string{"a/x": "hit\n", "b": "hit\n"})
	if err := os.Symlink("a", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..", filepath.Join(dir, "a", "cycle")); err != nil {
		t.Fatal(err)
	}
	for _, strategy := range strategies {
		t.Run(strategy, func(t *testing.T) {
			q := pagination.Query{Kind: "search", Path: dir, Pattern: "hit", Limit: 1, Mode: "files"}
			got := pages(t, engine(t, strategy), q)
			want := []pagination.Entry{{Path: "a/x"}, {Path: "alias/x"}, {Path: "b"}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("symlink alias/cycle traversal: got %+v; want %+v", got, want)
			}
		})
	}
}
