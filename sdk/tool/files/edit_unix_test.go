//go:build unix

package files_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestEditRejectsFIFO(t *testing.T) {
	if dir := os.Getenv("ZENLOOP_TEST_EDIT_FIFO_DIR"); dir != "" {
		if _, err := (filetools.EditFile{}).Execute(tooltest.Context(t, dir), args(map[string]any{"path": "fifo", "old_string": "a", "new_string": "b"})); err == nil {
			t.Fatal("FIFO accepted")
		}
		return
	}
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEditRejectsFIFO$")
	cmd.Env = append(os.Environ(), "ZENLOOP_TEST_EDIT_FIFO_DIR="+dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("FIFO subprocess: %v\n%s", err, output)
	}
}
