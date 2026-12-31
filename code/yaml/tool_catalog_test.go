package yaml_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestToolCatalogNamesAndConstruction(t *testing.T) {
	want := []string{"bash", "cancel_background", "edit", "execute_code", "fork_agent", "glob", "list_background", "read", "search", "view_image", "wait_agent", "wait_tool", "write"}
	names := code.ToolNames()
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("tool names=%v", names)
	}
	names[0] = "caller mutation"
	if !reflect.DeepEqual(code.ToolNames(), want) {
		t.Fatal("tool catalog names alias caller storage")
	}
	backend := &harnessBackend{}
	executor, err := sandbox.New(sandbox.Config{Backend: backend})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{
		WorkingDir: t.TempDir(), Model: harnessModel(nil), Sandbox: executor,
		RootOverrides: agentrecipe.AgentConfigUpdate{Tools: &want},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(toolNames(loaded.Root), want) {
		t.Fatalf("bound tools=%v", toolNames(loaded.Root))
	}
	if _, err := tool.NewRegistry(loaded.Root.Tools); err != nil {
		t.Fatalf("catalog contains invalid tool schemas: %v", err)
	}
	if backend.starts.Load() != 0 {
		t.Fatal("catalog construction started the sandbox")
	}
}

func TestToolCatalogEnforcesForegroundControls(t *testing.T) {
	for _, name := range []string{"wait_tool", "wait_agent", "list_background", "cancel_background"} {
		t.Run(name, func(t *testing.T) {
			_, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{
				WorkingDir: t.TempDir(), Model: harnessModel(nil),
				RootOverrides: agentrecipe.AgentConfigUpdate{
					Tools:     new([]string{name}),
					Execution: map[string]agentrecipe.ExecutionOverrides{name: {Mode: new("model-choice")}},
				},
			})
			if err == nil || !strings.Contains(err.Error(), "must run in the foreground") {
				t.Fatalf("background control %q: %v", name, err)
			}
		})
	}
}

func TestDeferredToolsYAMLInheritanceAndClearing(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".zenloop", "config.yaml")
	for _, root := range []string{"", "root:\n  deferred_tools: []\n"} {
		if err := os.WriteFile(path, []byte("defaults:\n  tools: [write]\n  deferred_tools: [{name: read}]\n"+root), 0600); err != nil {
			t.Fatal(err)
		}
		document, err := codeyaml.Load(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		config, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), document.Defaults, document.Root)
		if err != nil {
			t.Fatal(err)
		}
		if root == "" && !reflect.DeepEqual(config.DeferredTools, []agentrecipe.DeferredTool{{Name: "read"}}) {
			t.Fatal("omission lost inherited deferred tools")
		}
		if root != "" && len(config.DeferredTools) != 0 {
			t.Fatal("explicit empty did not clear")
		}
	}
	if err := os.WriteFile(path, []byte("root:\n  deferred_tools: [{name: read}]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	document, err := codeyaml.Load(t.Context(), dir)
	if err == nil {
		_, err = code.ResolveAgentConfig(code.DefaultAgentConfig(), document.Root)
	}
	if err == nil {
		t.Fatal("immediate/deferred overlap accepted")
	}
}

func TestDeferredToolsReloadChangesExposureWithoutInference(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, ".zenloop", "config.yaml"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("defaults:\n  compaction: {enabled: false}\nroot:\n  tools: [write, tool_search]\n  deferred_tools: [{name: read}]\n")
	var requests []model.Request
	m := harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		requests = append(requests, r)
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})
	session, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: m, Tools: []tool.Tool{tooltest.Search("read")}})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	check := func(wantRead bool, wantMode sdk.DeferredToolMode) {
		t.Helper()
		if err := session.Start("Inspect"); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, d := range requests[len(requests)-1].Tools().All() {
			names = append(names, d.Name())
		}
		if slices.Contains(names, "read") != wantRead {
			t.Fatalf("read visibility %v: %v", wantRead, names)
		}
		var mode sdk.DeferredToolMode
		for _, entry := range session.Definition().DeferredTools {
			if entry.Tool.Definition().Name == "read" {
				mode = entry.Mode
			}
		}
		if mode != wantMode {
			t.Fatalf("read mode = %q, want %q", mode, wantMode)
		}
	}
	check(false, sdk.DeferredToolHidden)
	for _, target := range []struct {
		text string
		read bool
		mode sdk.DeferredToolMode
	}{
		{"tools: [write, tool_search]\n  deferred_tools: [{name: read, mode: suggested}]", false, sdk.DeferredToolSuggested},
		{"tools: [read]\n  deferred_tools: []", true, ""},
		{"tools: [write, tool_search]\n  deferred_tools: [{name: read}]", false, sdk.DeferredToolHidden},
	} {
		write("defaults:\n  compaction: {enabled: false}\nroot:\n  " + target.text + "\n")
		before := len(requests)
		op, err := session.Reload(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(requests) != before {
			t.Fatal("reload invoked model")
		}
		check(target.read, target.mode)
	}
}

func TestRestoredCallerReadsAssignedDefinitionBySourceFilename(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\nsubagents: [reviewer]\ntools: [read]\ncompaction: {enabled: false}\n")
	writeHarnessFile(t, dir, ".zenloop/agents/different-filename.md", "---\nname: reviewer\ndescription: Performs review\n---\nassigned source marker")
	writeHarnessFile(t, dir, ".zenloop/agents/private.md", "---\nname: other\ndescription: Other helper\n---\nprivate source marker")
	client := harnessModel(func(_ context.Context, request model.Request) (model.Response, error) {
		last := request.Messages().At(request.Messages().Len() - 1)
		if results := last.ToolResults(); results.Len() != 0 {
			if results.Len() != 2 || results.At(0).HasError() || !strings.Contains(results.At(0).Data().String(), "assigned source marker") || !results.At(1).HasError() {
				return model.Response{}, fmt.Errorf("restored grants returned wrong tool results")
			}
			return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "verified"})}, nil
		}
		var calls []model.ToolCall
		for _, name := range []string{"different-filename.md", "private.md"} {
			args, _ := json.Marshal(map[string]string{"path": ".zenloop/agents/" + name})
			calls = append(calls, model.NewToolCall(model.ToolCallInput{ID: name, Name: "read", Arguments: args}))
		}
		return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: calls})}, nil
	})
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: client, ResolveModel: (&modelRecorder{}).factory}
	_, recipe, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	setup, _, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Recipe: recipe})
	if err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	err = session.StartInput(sdk.UserMessage{Text: "inspect assigned definition"})
	task := session
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(t.Context())
	if err != nil || result.Text != "verified" {
		t.Fatalf("verification: %+v, %v", result, err)
	}
}

func TestMCPConfigurationLoadsWithoutConnecting(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	text := "mcp:\n  servers:\n    fixture:\n      command: nonexistent-fixture-command\n      args: [server.py]\n      env: {TOKEN: value}\n      description: Fixture service\n      cwd: servers\n    web:\n      url: https://example.invalid/mcp\n      headers: {Authorization: Bearer-secret}\n"
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := codeyaml.Load(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	server := cfg.MCP.Servers["fixture"]
	if server.Command != "nonexistent-fixture-command" || len(server.Args) != 1 || server.Env["TOKEN"] != "value" || server.Cwd != "servers" || server.Description != "Fixture service" {
		t.Fatalf("configuration lost: %+v", server)
	}
	web := cfg.MCP.Servers["web"]
	if web.URL != "https://example.invalid/mcp" || web.Headers["Authorization"] != "Bearer-secret" {
		t.Fatalf("HTTP configuration lost: %+v", web)
	}
}

func TestMCPPrepassDoesNotResolveHostModelOptionsOrDiscoverSkills(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".agents/skills/broken"), 0700); err != nil {
		t.Fatal(err)
	}
	text := "defaults:\n  model:\n    options: {host_specific_option: true}\nmcp:\n  servers:\n    fixture:\n      command: nonexistent-fixture-command\n"
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".agents/skills/broken/SKILL.md"), []byte("malformed skill metadata"), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := codeyaml.LoadMCPConfig(t.Context(), dir)
	if err != nil {
		t.Fatalf("MCP prepass resolved unrelated model/skills: %v", err)
	}
	if config.Servers["fixture"].Command != "nonexistent-fixture-command" {
		t.Fatalf("MCP config lost: %+v", config)
	}
}

// harnessBackend records binding and workspace selection without duplicating transport.
var errHarnessBackend = errors.New("harness backend reached")

type harnessBackend struct {
	starts    atomic.Int32
	directory string
}

func (b *harnessBackend) Start(_ context.Context, dir string) (sandbox.Process, error) {
	if dir != b.directory {
		return nil, errors.New("incorrect workspace")
	}
	b.starts.Add(1)
	return nil, errHarnessBackend
}

func TestSandboxBindingAcrossDefinitions(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: example}\ntools: [bash, execute_code]\nsubagents: [child]\n")
	writeHarnessFile(t, dir, ".zenloop/agents/child.md", "---\nname: child\ndescription: Child\ntools: [bash, execute_code]\nsubagents: []\n---\nHelp.")
	recorder := &modelRecorder{}
	backend := &harnessBackend{directory: dir}
	executor, err := sandbox.New(sandbox.Config{Backend: backend})
	if err != nil {
		t.Fatal(err)
	}
	config := codeyaml.SessionConfig{WorkingDir: dir, Sandbox: executor, ResolveModel: recorder.factory, RootOverrides: rootModelOverride("example")}
	loaded, err := loadEffectiveSession(t, ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if backend.starts.Load() != 0 {
		t.Fatal("construction started backend")
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	for _, definition := range []*sdk.Agent{loaded.Root, loaded.Root.Subagents[0]} {
		for _, selected := range definition.Tools {
			args := json.RawMessage(`{"command":"ignored"}`)
			if selected.Definition().Name == "execute_code" {
				args = json.RawMessage(`{"code":"ignored"}`)
			}
			data, err := selected.Execute(tool.Context{Context: ctx, Files: files}, args)
			if !errors.Is(err, errHarnessBackend) || len(data.Data) != 0 {
				t.Fatalf("%v: %v %v", definition.Name, data, err)
			}
		}
	}
	if backend.starts.Load() != 4 {
		t.Fatalf("backend starts=%d", backend.starts.Load())
	}
	config.Sandbox = nil
	if _, err := loadEffectiveSession(t, ctx, config); err == nil {
		t.Fatal("execute_code accepted without sandbox")
	}
	config.Sandbox = executor
	config.Model = harnessModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})
	session, err := codeyaml.NewSession(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.WithoutCancel(ctx))
	op, err := reloadForTest(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	err = op.Wait(ctx)
	if err == nil {
		err = session.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	run, err := session.StartTool("bash", json.RawMessage(`{"command":"ignored"}`))
	if err != nil {
		t.Fatal(err)
	}
	data, err := run.Wait(ctx)
	if !errors.Is(err, errHarnessBackend) || len(data.Data) != 0 || backend.starts.Load() != 5 {
		t.Fatalf("reload: data=%v err=%v starts=%d", data, err, backend.starts.Load())
	}
}

func TestHarnessSandboxIsOffByDefault(t *testing.T) {
	dir := t.TempDir()
	trapDir := t.TempDir()
	marker := filepath.Join(trapDir, "invoked")
	for _, name := range []string{"docker", "podman"} {
		script := "#!/bin/sh\nprintf called >> '" + strings.ReplaceAll(marker, "'", "'\"'\"'") + "'\nexit 97\n"
		if err := os.WriteFile(filepath.Join(trapDir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", trapDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "unix:///invalid/should-not-be-used.sock")
	recorder := &modelRecorder{}
	loaded, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: recorder.factory, RootOverrides: rootModelOverride("example")})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	found := false
	for _, selected := range loaded.Root.Tools {
		if selected.Definition().Name == "execute_code" {
			t.Fatal("execute_code enabled by default")
		}
		if selected.Definition().Name != "bash" {
			continue
		}
		found = true
		data, err := selected.Execute(tool.Context{Context: t.Context(), Files: files}, json.RawMessage(`{"command":"printf default-host"}`))
		var out shell.ShellOutput
		if err != nil || json.Unmarshal(data.Data, &out) != nil || out.Stdout != "default-host" || out.ExitCode != 0 {
			t.Fatalf("data=%v err=%v", data, err)
		}
	}
	if !found {
		t.Fatal("default shell missing")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("container executable invoked: %v", err)
	}
}

func writeSkill(t *testing.T, root, name, content string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func skillContext(t *testing.T, dir string) tool.Context {
	t.Helper()
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := files.Close(); err != nil {
			t.Error(err)
		}
	})
	return tool.Context{Context: t.Context(), Files: files}
}

func discoveredCatalog(ctx context.Context, files *workspace.FS, roots []string) (*skill.Catalog, error) {
	definitions, err := skill.Discover(ctx, files, roots...)
	if err != nil {
		return nil, err
	}
	return skill.NewCatalog(definitions)
}

func TestProgressiveLoading(t *testing.T) {
	root := t.TempDir()
	path := writeSkill(t, root, "example", "---\nname: example\ndescription: |\n  Example skill with multiline YAML.\nallowed-tools: Read\nmetadata:\n  author: developer\n---\nUNLOADED_BODY")
	ctx := skillContext(t, root)
	catalog, err := discoveredCatalog(ctx, ctx.Files, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Skills()) != 1 || !strings.Contains(catalog.Skills()[0].Description, "Example skill") || strings.Contains(catalog.Skills()[0].Description, "UNLOADED_BODY") {
		t.Fatalf("catalog: %+v", catalog.Skills())
	}
	if err := os.WriteFile(path, []byte("---\nname: example\ndescription: Example\n---\nNEW_BODY"), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"example"}`))
	if err != nil || !strings.Contains(string(output.Data), "NEW_BODY") || !strings.Contains(string(output.Data), `"directory":"example"`) {
		t.Fatalf("load: %v %v", output, err)
	}
	if _, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"missing"}`)); err == nil {
		t.Fatal("unknown skill accepted")
	}
	items := catalog.Skills()
	items[0].Name = "changed"
	if catalog.Skills()[0].Name != "example" {
		t.Fatal("mutable catalog exposed")
	}
}

func TestDiscoveryErrors(t *testing.T) {
	for _, text := range []string{
		"no frontmatter",
		"---\nname: example\ndescription: missing end",
		"---\nname: other\ndescription: mismatch\n---\n",
		"---\nname: EXAMPLE\ndescription: bad name\n---\n",
		"---\nname: example\ndescription: ''\n---\n",
		"---\nname: example\nname: example\ndescription: duplicate YAML\n---\n",
	} {
		t.Run(text, func(t *testing.T) {
			root := t.TempDir()
			writeSkill(t, root, "example", text)
			ctx := skillContext(t, root)
			if _, err := discoveredCatalog(ctx, ctx.Files, []string{"."}); err == nil {
				t.Fatal("invalid skill accepted")
			}
		})
	}
	base := t.TempDir()
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	for _, root := range []string{a, b} {
		writeSkill(t, root, "same", "---\nname: same\ndescription: duplicate\n---\n")
	}
	ctx := skillContext(t, base)
	if _, err := discoveredCatalog(ctx, ctx.Files, []string{"a", "b"}); err == nil || !strings.Contains(err.Error(), "duplicate skill") {
		t.Fatalf("duplicates: %v", err)
	}
	if _, err := discoveredCatalog(ctx, ctx.Files, []string{"missing"}); err == nil {
		t.Fatal("missing explicit root accepted")
	}
	empty, err := discoveredCatalog(ctx, ctx.Files, nil)
	if err != nil || len(empty.Skills()) != 0 {
		t.Fatalf("empty catalog: %v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := discoveredCatalog(canceled, ctx.Files, []string{"a"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled discovery: %v", err)
	}
}

func TestDiscoveryAllowsExternalRootsAndSkillFiles(t *testing.T) {
	for _, mode := range []string{"absolute root", "parent root", "escaping root symlink", "escaping skill file", "skill directory symlink"} {
		t.Run(mode, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			outsidePath := writeSkill(t, outside, "example", "---\nname: example\ndescription: Outside\n---\nPRIVATE")
			roots := []string{"."}
			switch mode {
			case "absolute root":
				roots = []string{outside}
			case "parent root":
				relative, err := filepath.Rel(dir, outside)
				if err != nil {
					t.Fatal(err)
				}
				roots = []string{relative}
			case "escaping root symlink":
				relative, err := filepath.Rel(dir, outside)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(relative, filepath.Join(dir, "skills")); err != nil {
					t.Fatal(err)
				}
				roots = []string{"skills"}
			case "skill directory symlink":
				if err := os.Symlink(filepath.Dir(outsidePath), filepath.Join(dir, "example")); err != nil {
					t.Fatal(err)
				}
			case "escaping skill file":
				if err := os.Mkdir(filepath.Join(dir, "example"), 0700); err != nil {
					t.Fatal(err)
				}
				target, err := filepath.Rel(filepath.Join(dir, "example"), outsidePath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(dir, "example", "SKILL.md")); err != nil {
					t.Fatal(err)
				}
			}
			ctx := skillContext(t, dir)
			catalog, err := discoveredCatalog(ctx, ctx.Files, roots)
			if err != nil {
				t.Fatal(err)
			}
			body, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"example"}`))
			if mode == "escaping skill file" {
				if err == nil {
					t.Fatal("escaping skill file accepted")
				}
				return
			}
			if err != nil || !strings.Contains(string(body.Data), "PRIVATE") {
				t.Fatalf("external load: %v, %v", body, err)
			}
		})
	}
}

func TestDiscoveryPreservesOSPathResolution(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, filepath.Join(dir, "skills"), "example", "---\nname: example\ndescription: Expected skill\n---\nEXPECTED")
	writeSkill(t, filepath.Join(dir, "real", "skills"), "decoy", "---\nname: decoy\ndescription: Different directory\n---\nDECOY")
	if err := os.MkdirAll(filepath.Join(dir, "real", "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real/nested", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	ctx := skillContext(t, dir)
	catalog, err := discoveredCatalog(ctx, ctx.Files, []string{"link/../skills"})
	if err != nil {
		t.Fatal(err)
	}
	items := catalog.Skills()
	if len(items) != 1 || items[0].Name != "decoy" || items[0].Path != "link/../skills/decoy/SKILL.md" {
		t.Fatalf("configured root lost OS resolution semantics: %+v", items)
	}
	got, err := catalog.LoadTool().Execute(ctx, json.RawMessage(`{"name":"decoy"}`))
	if err != nil || !strings.Contains(string(got.Data), `DECOY"`) {
		t.Fatalf("loading selected a different directory: %v, %v", got, err)
	}
}
