package docker

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestDockerIsolation(t *testing.T) {
	if os.Getenv("ZENLOOP_DOCKER_TESTS") != "1" {
		t.Skip("set ZENLOOP_DOCKER_TESTS=1 and build the sandbox image")
	}
	image := os.Getenv("ZENLOOP_SANDBOX_IMAGE")
	if image == "" {
		image = "zenloop-sandbox:test"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	t.Setenv("OPENAI_API_KEY", "HOST_SECRET_CANARY")
	// A dedicated Docker client config with a fixed endpoint tests proxy injection.
	endpoint, err := exec.CommandContext(ctx, "docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_HOST", strings.TrimSpace(string(endpoint)))
	t.Setenv("DOCKER_CONTEXT", "")
	config := t.TempDir()
	if err := os.WriteFile(filepath.Join(config, "config.json"), []byte(`{"proxies":{"default":{"httpProxy":"http://proxy-user:PROXY_SECRET_CANARY@invalid:3128"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_CONFIG", config)
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("HOST_SECRET_CANARY"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	backend := testDocker(t, Config{DiscoverEndpoint: true, Image: image})
	e, err := sandbox.New(sandbox.Config{Backend: backend, Tools: []tool.Tool{filetools.ReadFile{}}})
	if err != nil {
		t.Fatal(err)
	}
	source := `
import os, pathlib, socket
from zenloop_tools import tools
assert os.getuid()!=0
assert not pathlib.Path("/var/run/docker.sock").exists()
assert not pathlib.Path("/run/secrets").exists()
assert not pathlib.Path("OUTSIDE").exists()
for path in ("/proc/self/environ","/proc/1/environ"):
    value=pathlib.Path(path).read_bytes()
    assert b"HOST_SECRET_CANARY" not in value and b"PROXY_SECRET_CANARY" not in value
assert len(pathlib.Path("/proc/net/route").read_text().splitlines())==1
assert "CapEff:\t0000000000000000" in pathlib.Path("/proc/self/status").read_text()
try:
    pathlib.Path("/immutable-root").write_text("forbidden")
except OSError:
    pass
else:
    raise AssertionError("root filesystem writable")
with socket.socket() as connection:
    connection.settimeout(.5)
    assert connection.connect_ex(("1.1.1.1",443))!=0
pathlib.Path("persisted.txt").write_text("shared workspace")
assert tools.call("read",{"path":"persisted.txt"})=={"path":"persisted.txt","text":"1: shared workspace\n","start_line":1,"end_line":1,"next_line":None,"next_cursor":None,"truncated":False}
print("isolated")
`
	source = strings.ReplaceAll(source, "OUTSIDE", outside)
	args, _ := json.Marshal(map[string]string{"code": source})
	data, err := e.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, args)
	var out shell.ShellOutput
	_ = json.Unmarshal(data.Data, &out)
	if err != nil || out.Stdout != "isolated\n" || out.Stderr != "" {
		t.Fatalf("output=%v error=%v", data, err)
	}
	next, _ := json.Marshal(map[string]string{"command": "items=(one two); [[ ${#items[@]} -eq 2 ]] && cat persisted.txt"})
	data, err = e.ShellTool().Execute(tool.Context{Context: ctx, Files: files}, next)
	_ = json.Unmarshal(data.Data, &out)
	if err != nil || out.Stdout != "shared workspace" {
		t.Fatalf("workspace not persisted: %v %v", data, err)
	}
	// Descendants may detach from process groups; removing the container must stop them.
	next = json.RawMessage(`{"command":"(sleep 2; touch escaped) >/dev/null 2>&1 & printf done"}`)
	data, err = e.ShellTool().Execute(tool.Context{Context: ctx, Files: files}, next)
	if err != nil {
		t.Fatalf("descendant cleanup: %v %v", data, err)
	}
	remaining, err := exec.CommandContext(ctx, "docker", "ps", "--all", "--format", "{{.Names}}", "--filter", "label=zenloop.backend="+backend.id).Output()
	if err != nil || len(remaining) != 0 {
		t.Fatalf("containers remain: %s %v", remaining, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "escaped")); !os.IsNotExist(err) {
		t.Fatalf("descendant escaped: %v", err)
	}
}
