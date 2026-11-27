package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func args(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func toolContext(t *testing.T, dir string) tool.Context {
	t.Helper()
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	return tool.Context{Context: t.Context(), Files: files, Agent: &agentctx.Agent{Session: &agentctx.Session{WorkingDir: files.WorkingDir()}}}
}

func TestFileTools(t *testing.T) {
	dir := t.TempDir()
	w := builtin.WriteFile{}
	r := builtin.ReadFile{}
	ctx := toolContext(t, dir)
	if _, err := w.Execute(ctx, args(map[string]string{"path": "hello.txt", "content": "hello 🌎"})); err != nil {
		t.Fatal(err)
	}
	got, err := r.Execute(ctx, args(map[string]string{"path": "hello.txt"}))
	var read builtin.ReadFileOutput
	if decodeErr := json.Unmarshal(got.Data, &read); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if err != nil || read.Text != "1: hello 🌎\n" || read.StartLine != 1 || read.EndLine != 1 {
		t.Fatalf("%v, %v", got, err)
	}
	if _, err := w.Execute(ctx, args(map[string]string{"path": "hello.txt", "content": ""})); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Execute(ctx, args(map[string]string{"path": "hello.txt"})); err == nil {
		t.Fatal("missing content accepted")
	}
	if _, err := w.Execute(ctx, args(map[string]string{"path": "missing/file", "content": "x"})); err == nil {
		t.Fatal("missing parent accepted")
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Execute(ctx, args(map[string]string{"path": outside, "content": "changed"})); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Execute(ctx, args(map[string]string{"path": outside})); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "changed" {
		t.Fatalf("outside file changed: %q %v", data, err)
	}
	if raw, err := r.Execute(ctx, args(map[string]string{"path": "."})); err != nil {
		t.Fatal(err)
	} else {
		var listing builtin.ReadFileOutput
		if err := json.Unmarshal(raw.Data, &listing); err != nil || listing.Path != "." || listing.Text == "" {
			t.Fatalf("directory listing: %v %v", raw, err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.Execute(tool.Context{Context: canceled, Files: ctx.Files}, args(map[string]string{"path": "canceled", "content": "x"})); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "canceled")); !os.IsNotExist(err) {
		t.Fatal("canceled write changed file")
	}
	if _, err := r.Execute(tool.Context{Context: canceled, Files: ctx.Files}, args(map[string]string{"path": "hello.txt"})); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
}

func TestReadFileBoundsAndEncoding(t *testing.T) {
	for _, tc := range []struct {
		name, content, errorText string
		limit                    int64
	}{
		{name: "empty", content: "", limit: 1},
		{name: "exact UTF-8 byte limit", content: "é", limit: 6},
		{name: "one byte over limit", content: "é", limit: 5, errorText: "limit"},
		{name: "invalid UTF-8", content: "\xff", limit: 32, errorText: "UTF-8"},
		{name: "negative limit", content: "x", limit: -1, errorText: "invalid file-read limit"},
		{name: "overflowing limit", content: "x", limit: 1<<63 - 1, errorText: "invalid file-read limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "input"), []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := (builtin.ReadFile{MaxBytes: tc.limit}).Execute(toolContext(t, dir), json.RawMessage(`{"path":"input"}`))
			if tc.errorText != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errorText) || len(got.Data) != 0 {
					t.Fatalf("read: content=%v error=%v; want %v error and no content", got, err, tc.errorText)
				}
			} else {
				var out builtin.ReadFileOutput
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(got.Data, &out); err != nil {
					t.Fatal(err)
				}
				want := ""
				if tc.content != "" {
					want = "1: " + tc.content + "\n"
				}
				if out.Text != want || out.Path != "input" {
					t.Fatalf("read=%v, want text=%v", got, want)
				}
			}
		})
	}
}

func TestShellOutputAndFailure(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix shell")
	}
	dir := t.TempDir()
	s := builtin.Shell{MaxOutputBytes: 4}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tc := toolContext(t, dir)
	tc.Context = ctx
	text, err := s.Execute(tc, args(map[string]string{"command": "printf 123456; printf abcdef >&2; exit 7"}))
	if err == nil {
		t.Fatal("exit failure not reported")
	}
	var out builtin.ShellOutput
	if err := json.Unmarshal([]byte(text.Data), &out); err != nil {
		t.Fatal(err)
	}
	if out.Stdout != "1234" || out.Stderr != "abcd" || out.ExitCode != 7 || !out.StdoutTruncated || !out.StderrTruncated {
		t.Fatalf("output: %+v", out)
	}
	text, err = s.Execute(tc, args(map[string]string{"command": "dd if=/dev/zero bs=1024 count=256 2>/dev/null; printf drained > marker"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(text.Data), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Stdout) != 4 || !out.StdoutTruncated {
		t.Fatalf("capture not bounded: %+v", out)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "marker")); err != nil || string(data) != "drained" {
		t.Fatalf("output was not drained: %s %v", data, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := (builtin.Shell{}).Execute(tc, args(map[string]string{"command": "printf forbidden > marker-cwd", "cwd": "sub"})); err == nil {
		t.Fatal("removed cwd argument accepted")
	}
	for _, name := range []string{"marker-cwd", "sub/marker-cwd"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatal("invalid arguments ran shell")
		}
	}
	text, err = (builtin.Shell{}).Execute(tc, args(map[string]string{"command": "pwd"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(text.Data), &out); err != nil {
		t.Fatal(err)
	}
	actual, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	printedPath, err := filepath.EvalSymlinks(strings.TrimSpace(out.Stdout))
	if err != nil {
		t.Fatal(err)
	}
	if printedPath != actual {
		t.Fatalf("cwd: %q, want %q", out.Stdout, actual)
	}
}

func TestShellCancellationKillsDescendants(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix process groups")
	}
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tc := toolContext(t, dir)
	tc.Context = ctx
	done := make(chan error, 1)
	go func() {
		_, err := (builtin.Shell{}).Execute(tc, args(map[string]string{"command": "(sleep 0.3; printf survived > escaped) & printf ready > ready; wait"}))
		done <- err
	}()
	deadline := time.After(2 * time.Second)
	ready := time.NewTicker(time.Millisecond)
	defer ready.Stop()
waitReady:
	for {
		select {
		case <-deadline:
			t.Fatal("shell did not start")
		case <-ready.C:
			if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
				break waitReady
			}
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shell did not cancel")
	}
	time.Sleep(350 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "escaped")); !os.IsNotExist(err) {
		t.Fatal("descendant survived cancellation")
	}
}
