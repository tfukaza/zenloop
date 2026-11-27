//go:build darwin || linux

package integration_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// TestTextToolsRejectNamedPipes uses child processes so a blocking-open regression
// is killed at the deadline rather than leaving an unjoinable tool goroutine.
func TestTextToolsRejectNamedPipes(t *testing.T) {
	const modeEnv = "ZENLOOP_TEST_FIFO_MODE"
	const rootEnv = "ZENLOOP_TEST_FIFO_ROOT"
	const linkEnv = "ZENLOOP_TEST_FIFO_SYMLINK"
	if mode := os.Getenv(modeEnv); mode != "" {
		runNamedPipeOperation(t, mode, os.Getenv(rootEnv), os.Getenv(linkEnv) == "true")
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"read", "write", "search", "glob-discovery", "search-discovery", "discover", "load_skill"} {
		for _, symlink := range []bool{false, true} {
			t.Run(mode+"/symlink="+strconv.FormatBool(symlink), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, executable, "-test.run=^TestTextToolsRejectNamedPipes$")
				cmd.Env = append(os.Environ(), modeEnv+"="+mode, rootEnv+"="+t.TempDir(), linkEnv+"="+strconv.FormatBool(symlink))
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("named pipe was not rejected promptly: %v\n%s", err, output)
				}
			})
		}
	}
}

func runNamedPipeOperation(t *testing.T, mode, root string, symlink bool) {
	t.Helper()
	files, err := workspace.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	ctx := tool.Context{Context: t.Context(), Files: files}
	path := filepath.Join(root, "file")
	var catalog *skill.Catalog
	if mode == "discover" || mode == "load_skill" {
		directory := filepath.Join(root, "example")
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
		path = filepath.Join(directory, "SKILL.md")
		if mode == "load_skill" {
			if err := os.WriteFile(path, []byte("---\nname: example\ndescription: Example skill\n---\nBody"), 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			definitions, discoverErr := codeyaml.DiscoverSkills(ctx, files, []string{"."})
			if discoverErr != nil {
				t.Fatal(discoverErr)
			}
			catalog, err = skill.NewCatalog(definitions)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
	}
	fifo := path
	if symlink {
		fifo = filepath.Join(root, "pipe")
	}
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if symlink {
		if err := os.Symlink(mustRelativePath(t, filepath.Dir(path), fifo), path); err != nil {
			t.Fatal(err)
		}
	}
	args, err := json.Marshal(map[string]string{"path": mustRelativePath(t, root, path)})
	if err != nil {
		t.Fatal(err)
	}
	switch mode {
	case "search":
		args, _ = json.Marshal(map[string]string{"path": mustRelativePath(t, root, path), "pattern": "text"})
		_, err = (builtin.Search{}).Execute(ctx, args)
	case "glob-discovery":
		data, err := (builtin.Glob{}).Execute(ctx, json.RawMessage(`{"pattern":"**/*"}`))
		if err != nil {
			t.Fatal(err)
		}
		var out builtin.GlobOutput
		if err := json.Unmarshal(data.Data, &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Paths) != 0 {
			t.Fatalf("FIFO discovered: %v", data)
		}
		return
	case "search-discovery":
		data, err := (builtin.Search{}).Execute(ctx, json.RawMessage(`{"pattern":"text"}`))
		if err != nil {
			t.Fatal(err)
		}
		var out builtin.SearchOutput
		if err := json.Unmarshal(data.Data, &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Matches) != 0 {
			t.Fatalf("FIFO searched: %v", data)
		}
		return
	case "read":
		_, err = (builtin.ReadFile{}).Execute(ctx, args)
	case "write":
		args, err = json.Marshal(map[string]string{"path": mustRelativePath(t, root, path), "content": "text"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = (builtin.WriteFile{}).Execute(ctx, args)
	case "discover":
		_, err = codeyaml.DiscoverSkills(ctx, files, []string{"."})
	case "load_skill":
		_, err = catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"example"}`))
	default:
		t.Fatalf("unexpected operation %q", mode)
	}
	if err == nil {
		t.Fatal("named pipe accepted as a regular text file")
	}
}

func TestFileToolsFollowRegularSymlinks(t *testing.T) {
	dir := t.TempDir()
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	ctx := tool.Context{Context: t.Context(), Files: files}
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if err := os.WriteFile(target, []byte("long original contents"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", link); err != nil {
		t.Fatal(err)
	}
	if _, err := (builtin.WriteFile{}).Execute(ctx, json.RawMessage(`{"path":"link","content":"short"}`)); err != nil {
		t.Fatal(err)
	}
	got, err := (builtin.ReadFile{}).Execute(ctx, json.RawMessage(`{"path":"link"}`))
	var read builtin.ReadFileOutput
	if decodeErr := json.Unmarshal(got.Data, &read); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if err != nil || read.Text != "1: short\n" || read.Path != "link" {
		t.Fatalf("read through symlink: %v, %v", got, err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "short" {
		t.Fatalf("target was not replaced: %q, %v", data, err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink was replaced: %v", err)
	}
	info, err = os.Stat(target)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("existing file permissions changed: %v", err)
	}
}

func mustRelativePath(t *testing.T, base, path string) string {
	t.Helper()
	relative, err := filepath.Rel(base, path)
	if err != nil {
		t.Fatal(err)
	}
	return relative
}
