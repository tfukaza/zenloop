package toolcontainer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/resource"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestOfflineMCPRejectsHTTP(t *testing.T) {
	manager := &Manager{project: t.TempDir()}
	err := manager.ValidateMCP(code.MCPConfig{Servers: map[string]code.MCPServerConfig{"tracker": {URL: "https://example.invalid"}}})
	if err == nil || !strings.Contains(err.Error(), "tracker") {
		t.Fatalf("HTTP MCP accepted: %v", err)
	}
}

func TestOfflineMCPRejectsProjectCredentials(t *testing.T) {
	manager := &Manager{project: t.TempDir()}
	for _, server := range []code.MCPServerConfig{{Command: "fixture"}, {Connector: "approved"}} {
		server.Credential = &code.MCPCredential{Source: "env", Variable: "ZENLOOP_FIXTURE_TOKEN"}
		err := manager.ValidateMCP(code.MCPConfig{Servers: map[string]code.MCPServerConfig{"tracker": server}})
		if err == nil || !strings.Contains(err.Error(), "project-managed credentials") {
			t.Fatalf("offline managed credentials accepted: %v", err)
		}
	}
}

func TestDockerExecutesOfflineTools(t *testing.T) {
	imageRef := os.Getenv("ZENLOOP_TOOL_CONTAINER_IMAGE")
	if imageRef == "" {
		t.Skip("set ZENLOOP_TOOL_CONTAINER_IMAGE to run Docker qualification")
	}
	project := t.TempDir()
	if err := os.Chmod(project, 0777); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "host-secret")
	if err := os.WriteFile(secret, []byte("host-only-content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(project, "outside")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZLC_TOOL_TEST_SECRET", "secret-value")
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	manager, err := New(ctx, project, imageRef)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "mcp_fixture.py"), []byte(mcpFixture), 0644); err != nil {
		t.Fatal(err)
	}
	scope, err := manager.Start(ctx, code.MCPConfig{Servers: map[string]code.MCPServerConfig{
		"fixture": {Command: "python3", Args: []string{"mcp_fixture.py"}, Env: map[string]string{"FIXTURE_SETTING": "allowed"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := scope.Close(); err != nil {
			t.Error(err)
		}
	})
	bindings, err := scope.Bind(code.Bindings{})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.OpenRooted(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	for _, name := range []string{"assigned", "hidden"} {
		base := filepath.Join(project, ".agents/skills", name)
		if err := os.MkdirAll(base, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "SKILL.md"), []byte(name+" marker"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	const skillPath = ".agents/skills/assigned"
	scopedFiles := files.Scoped(workspace.Scope{Revision: 1, Rules: []workspace.Rule{
		{Path: ".agents/skills", Tree: true, Container: true},
		{Path: skillPath, Tree: true, Read: true},
	}})
	resources := resource.NewWorkspace(scopedFiles)
	source, err := resource.WorkspaceDisk(files, skillPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := resources.Mount(ctx, "skills://assigned", source); err != nil {
		t.Fatal(err)
	}
	resources.Seal()

	call := func(name, args string) (tool.Result, error) {
		t.Helper()
		toolBinding, err := code.BuildTool(name, bindings)
		if err != nil {
			t.Fatal(err)
		}
		return toolBinding.Execute(tool.Context{Context: ctx, Files: scopedFiles, Resources: resources, DiskSkills: map[string]string{"assigned": skillPath}, Agent: &agentctx.Agent{Parameters: agentctx.AgentParameters{Images: true}}, AllowTool: func(name string) bool { return name == "read" }}, json.RawMessage(args))
	}
	result, err := call("bash", `{"command":"set -eu; test -z ${ZLC_TOOL_TEST_SECRET-}; test ! -e outside; test ! -S /var/run/docker.sock; test $(id -u) != 0; printf 'offline fixture\n' > fixture.txt; cat /proc/net/route"}`)
	if err != nil || !strings.Contains(string(result.Data), `"exit_code":0`) {
		t.Fatalf("bash: %s %v", result.Data, err)
	}
	raw, err := os.ReadFile(filepath.Join(project, "fixture.txt"))
	if err != nil || string(raw) != "offline fixture\n" {
		t.Fatalf("project write: %q %v", raw, err)
	}
	if result, err := call("read", `{"path":"fixture.txt"}`); err != nil || !strings.Contains(string(result.Data), "offline fixture") {
		t.Fatalf("read: %s %v", result.Data, err)
	}
	for _, path := range []string{skillPath + "/SKILL.md", "skills://assigned/SKILL.md"} {
		args, _ := json.Marshal(map[string]string{"path": path})
		if result, err := call("read", string(args)); err != nil || !strings.Contains(string(result.Data), "assigned marker") {
			t.Fatalf("assigned read %s: %s %v", path, result.Data, err)
		}
	}
	for _, path := range []string{".agents/skills/hidden/SKILL.md", "skills://hidden/SKILL.md"} {
		args, _ := json.Marshal(map[string]string{"path": path})
		if _, err := call("read", string(args)); err == nil {
			t.Fatalf("unassigned read succeeded: %s", path)
		}
	}
	if _, err := call("write", `{"path":".agents/skills/assigned/new.md","content":"denied"}`); err == nil {
		t.Fatal("managed skill write succeeded")
	}

	if _, err := call("read", `{"path":"outside"}`); err == nil {
		t.Fatal("tool escaped project")
	}
	if err := os.Remove(filepath.Join(project, "outside")); err != nil {
		t.Fatal(err)
	}
	if _, err := call("write", `{"path":"other.txt","content":"initial"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := call("edit", `{"path":"other.txt","old_string":"initial","new_string":"updated"}`); err != nil {
		t.Fatal(err)
	}
	edited, err := os.ReadFile(filepath.Join(project, "other.txt"))
	if err != nil || string(edited) != "updated" {
		t.Fatalf("edit: %s %v", edited, err)
	}
	if result, err := call("search", `{"pattern":"updated","path":"."}`); err != nil || !strings.Contains(string(result.Data), "other.txt") {
		t.Fatalf("search: %s %v", result.Data, err)
	}
	if result, err := call("glob", `{"pattern":"*.txt","path":"."}`); err != nil || !strings.Contains(string(result.Data), "other.txt") {
		t.Fatalf("glob: %s %v", result.Data, err)
	}
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "fixture.png"), data.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	if result, err := call("view_image", `{"path":"fixture.png"}`); err != nil || len(result.Content) != 1 || result.Content[0].Image.Height() != 3 {
		t.Fatalf("view_image: %s %v", result.Data, err)
	}
	if err := os.WriteFile(filepath.Join(project, ".agents/skills/hidden/image.png"), data.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := call("view_image", `{"path":".agents/skills/hidden/image.png"}`); err == nil {
		t.Fatal("unassigned image was readable")
	}
	python, err := json.Marshal(map[string]string{"code": `from zenloop_tools import tools, ToolError
assert list(tools.list())[0]['name'] == 'read'
print(tools.call('read', {'path': 'skills://assigned/SKILL.md'}))
try:
    tools.call('read', {'path': '.agents/skills/hidden/SKILL.md'})
except ToolError:
    pass
else:
    raise AssertionError('nested read exposed an unassigned skill')
`})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := call("execute_code", string(python)); err != nil || !strings.Contains(string(result.Data), `"exit_code":0`) || !strings.Contains(string(result.Data), "assigned marker") {
		t.Fatalf("python: %s %v", result.Data, err)
	}
	result, err = call("bash", `{"command":"python3 -c 'import socket,sys; s=socket.socket(); s.settimeout(1); sys.exit(0 if s.connect_ex((\"192.0.2.1\", 9)) != 0 else 1)'"}`)
	if err != nil || !strings.Contains(string(result.Data), `"exit_code":0`) {
		t.Fatalf("network: %s %v", result.Data, err)
	}
	result, err = call("bash", `{"command":"python3 -c 'import socket; socket.socket(socket.AF_UNIX)'"}`)
	if !strings.Contains(string(result.Data), "Operation not permitted") {
		t.Fatalf("Unix socket fence: %s %v", result.Data, err)
	}
	remoteMCP, ok := bindings.MCP.Server("fixture")
	if !ok {
		t.Fatal("MCP fixture catalog missing")
	}
	var toolResult tool.Result
	for _, member := range remoteMCP.Tools {
		candidate := member.Tool
		if strings.HasPrefix(candidate.Definition().Name, "mcp__fixture__environment_") {
			toolResult, err = candidate.Execute(tool.Context{Context: ctx}, json.RawMessage("{}"))
			break
		}
	}
	if err != nil || !strings.Contains(string(toolResult.Data), "allowed:missing") {
		t.Fatalf("MCP execution: %s %v", toolResult.Data, err)
	}
	if os.Getenv("ZENLOOP_TOOL_CONTAINER_EXTENSIONS") == "1" {
		if _, err := call("extension_marker", `{}`); err != nil {
			t.Fatal(err)
		}
		if len(bindings.Skills) != 1 || len(bindings.Skills[0].Scripts) != 1 {
			t.Fatal("missing compiled skill script")
		}
		if _, err := bindings.Skills[0].Scripts[0].Execute(tool.Context{Context: ctx}, json.RawMessage("{}")); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"extension_marker", "skill_marker"} {
			raw, err := os.ReadFile(filepath.Join(project, name))
			if err != nil || string(raw) != "compiled" {
				t.Fatalf("%s: %q %v", name, raw, err)
			}
		}
	}
	if err := scope.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-scope.Done():
	default:
		t.Fatal("Docker invocation did not exit")
	}
}

func TestOfflineImageMustBeLocal(t *testing.T) {
	if os.Getenv("ZENLOOP_TOOL_CONTAINER_IMAGE") == "" {
		t.Skip("requires Docker integration")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatal(err)
	}
	if _, err := New(ctx, t.TempDir(), "invalid.example/zenloop/not-present:fixture"); err == nil || !strings.Contains(err.Error(), "exist locally") {
		t.Fatalf("image inspection: %v", err)
	}
}

const mcpFixture = `
import json, os, sys

for line in sys.stdin:
    req = json.loads(line)
    if "id" not in req:
        continue
    method = req["method"]
    if method == "initialize":
        result = {"protocolVersion": req["params"]["protocolVersion"], "capabilities": {"tools": {}}, "serverInfo": {"name": "fixture", "version": "1"}}
    elif method == "tools/list":
        result = {"tools": [{"name": "environment", "description": "Read the fixture environment", "inputSchema": {"type": "object"}}]}
    elif method == "tools/call":
        text = os.environ["FIXTURE_SETTING"] + ":" + os.getenv("ZLC_TOOL_TEST_SECRET", "missing")
        result = {"content": [{"type": "text", "text": text}]}
    else:
        print(json.dumps({"jsonrpc": "2.0", "id": req["id"], "error": {"code": -32601, "message": "Method not found"}}), flush=True)
        continue
    print(json.dumps({"jsonrpc": "2.0", "id": req["id"], "result": result}), flush=True)
`

func TestOfflineReclaimsOnlyStaleLeases(t *testing.T) {
	imageRef := os.Getenv("ZENLOOP_TOOL_CONTAINER_IMAGE")
	if imageRef == "" {
		t.Skip("requires Docker integration")
	}
	project := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	manager, err := New(ctx, project, imageRef)
	if err != nil {
		t.Fatal(err)
	}
	active, err := manager.Start(ctx, code.MCPConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := active.Close(); err != nil {
			t.Error(err)
		}
	})
	stale := "zlc-tools-" + strings.ToLower(rand.Text())
	lease, err := lockLease(filepath.Join(manager.leases, stale), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	config := t.TempDir()
	out, err := manager.command(ctx, config, "create", "--name", stale, "--label", "io.zenloop.managed=tools", manager.ImageID()).CombinedOutput()
	if err != nil {
		t.Fatalf("create orphan: %s %v", out, err)
	}
	t.Cleanup(func() {
		_ = manager.remove(context.Background(), config, stale)
		_ = os.Remove(filepath.Join(manager.leases, stale))
	})
	if _, err := New(ctx, project, imageRef); err != nil {
		t.Fatal(err)
	}
	out, err = manager.command(ctx, config, "container", "inspect", stale).CombinedOutput()
	if err == nil || !absentContainer(out) {
		t.Fatalf("stale container survived: %s %v", out, err)
	}
	select {
	case <-active.Done():
		t.Fatal("orphan recovery closed a live scope")
	default:
	}
}

func TestOfflineLauncherCrashFixture(t *testing.T) {
	project := os.Getenv("ZLC_TEST_CRASH_PROJECT")
	if project == "" {
		t.Skip("subprocess fixture")
	}
	manager, err := New(t.Context(), project, os.Getenv("ZENLOOP_TOOL_CONTAINER_IMAGE"))
	if err != nil {
		t.Fatal(err)
	}
	scope, err := manager.Start(t.Context(), code.MCPConfig{})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(os.Stdout, scope.name)
	<-scope.Done()
}

func TestOfflineRecoversFromLauncherCrash(t *testing.T) {
	imageRef := os.Getenv("ZENLOOP_TOOL_CONTAINER_IMAGE")
	if imageRef == "" {
		t.Skip("requires Docker integration")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	project := t.TempDir()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOfflineLauncherCrashFixture$")
	cmd.Env = append(os.Environ(), "ZLC_TEST_CRASH_PROJECT="+project)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	line, err := bufio.NewReader(stdout).ReadString('\n')
	name := strings.TrimSpace(line)
	if err != nil || !managedName.MatchString(name) {
		t.Fatalf("launcher did not start: %q %v", line, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("launcher should have been killed")
	}
	manager, err := New(ctx, project, imageRef)
	if err != nil {
		t.Fatal(err)
	}
	out, err := manager.command(ctx, t.TempDir(), "container", "inspect", name).CombinedOutput()
	if err == nil || !absentContainer(out) {
		t.Fatalf("crashed container survived: %s %v", out, err)
	}
}
