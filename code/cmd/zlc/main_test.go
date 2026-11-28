package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code/internal/testfixture"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

type fakeModel func(context.Context, model.Request) (model.Response, error)

func (fakeModel) ModelID() string           { return "test" }
func (fakeModel) InputContextWindow() int64 { return 128000 }

func (f fakeModel) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

type providerOptions struct {
	model           string
	maxOutputTokens int
}

func useFactories(t *testing.T, entries map[string]func(providerOptions) (model.Model, error)) {
	t.Helper()
	oldResolver, oldProviders := resolveModel, compiledProviders
	compiledProviders = func() []string {
		names := make([]string, 0, len(entries))
		for name := range entries {
			names = append(names, name)
		}
		sort.Strings(names)
		return names
	}
	resolveModel = func(ctx context.Context, selected code.ModelDefinition) (model.Model, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		names := compiledProviders()
		if selected.Client == "" && len(names) == 1 {
			selected.Client = names[0]
		}
		fn, ok := entries[selected.Client]
		if !ok {
			return nil, fmt.Errorf("choose a provider from compiled providers: %s", strings.Join(names, ", "))
		}
		return fn(providerOptions{selected.ID, selected.MaxOutputTokens})
	}
	t.Cleanup(func() { resolveModel, compiledProviders = oldResolver, oldProviders })
}

func writeHarnessFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if name == "config.yaml" {
		content = testfixture.RootYAML(content)
	}
	root := ".zenloop"
	if strings.HasPrefix(name, "skills/") {
		root = ".agents"
	}
	path := filepath.Join(dir, root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func toolNames(tools model.List[model.ToolDefinition]) []string {
	names := make([]string, tools.Len())
	for i, tool := range tools.All() {
		names[i] = tool.Name()
	}
	sort.Strings(names)
	return names
}

func TestCLICompositionAndStdin(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "skills: [example]\n")
	writeHarnessFile(t, dir, "skills/example/SKILL.md", "---\nname: example\ndescription: Test skill\n---\nPRIVATE_SKILL_BODY")
	writeHarnessFile(t, dir, "skills/unselected/SKILL.md", "---\nname: unselected\ndescription: Unselected skill\n---\nPRIVATE_UNUSED_BODY")
	var received model.Request
	calls := 0
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(o providerOptions) (model.Model, error) {
		if o.model != "test-model" || o.maxOutputTokens != 99 {
			t.Errorf("provider options: %+v", o)
		}
		return fakeModel(func(ctx context.Context, r model.Request) (model.Response, error) {
			calls++
			if calls != 1 {
				return model.Response{}, errors.New("unexpected additional request")
			}
			received = r
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "answer"}), StopReason: model.Complete}, nil
		}), nil
	}})
	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"--model", "test-model", "--cwd", dir, "--max-output-tokens", "99", "--system-prompt", "Custom guidance", "--json", "--verbose"}, strings.NewReader("stdin prompt"), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	var output sdk.TaskResult
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatal(err)
	}
	if output.Text != "answer" || calls != 1 || !reflect.DeepEqual(toolNames(received.Tools()), []string{"bash", "edit", "glob", "load_skill", "read", "search", "write"}) || received.Messages().Len() != 1 || received.Messages().At(0).Text() != "stdin prompt" {
		t.Fatalf("CLI composition: %+v, %+v", output, received)
	}
	if !strings.Contains(received.SystemPrompt(), "Custom guidance") || !strings.Contains(received.SystemPrompt(), "skills://") || strings.Contains(received.SystemPrompt(), "PRIVATE_SKILL_BODY") || strings.Contains(received.SystemPrompt(), "Unselected skill") {
		t.Fatalf("skill selection: %s", received.SystemPrompt())
	}
	if !strings.Contains(stderr.String(), "model_start") {
		t.Fatal("activity log missing")
	}
}

func TestCLIErrorsAndHelp(t *testing.T) {
	useFactories(t, map[string]func(providerOptions) (model.Model, error){})
	var out, diagnostics bytes.Buffer
	if err := run(context.Background(), []string{"providers"}, strings.NewReader(""), &out, &diagnostics); err != nil || !strings.Contains(out.String(), "No providers") {
		t.Fatalf("%s %v", out.String(), err)
	}
	if err := run(context.Background(), []string{"--model", "fake", "--prompt", "hello"}, strings.NewReader(""), &out, &diagnostics); err == nil || !strings.Contains(err.Error(), "build with") {
		t.Fatalf("no-provider build: %v", err)
	}
	for _, args := range [][]string{{"help"}, {"--help"}, {"-h"}} {
		if err := run(context.Background(), args, strings.NewReader(""), &out, &diagnostics); err != nil {
			t.Fatal(err)
		}
	}
	factory := func(providerOptions) (model.Model, error) {
		return fakeModel(func(context.Context, model.Request) (model.Response, error) {
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant}), StopReason: model.Complete}, nil
		}), nil
	}
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"one": factory, "two": factory})
	dir := t.TempDir()
	for _, args := range [][]string{
		{"bogus"},
		{"providers", "extra"},
		{"--cwd", dir, "--model", "fake", "--prompt", "hello"},
		{"--cwd", dir, "--client", "missing", "--model", "fake", "--prompt", "hello"},
		{"--cwd", dir, "--client", "one", "--prompt", "hello"},
		{"--cwd", dir, "--client", "one", "--model", "fake", "--prompt", ""},
		{"--cwd", dir, "--client", "one", "--model", "fake", "--max-concurrent-tools", "-1", "--prompt", "hello"},
		{"--unknown"},
	} {
		if err := run(context.Background(), args, strings.NewReader(""), &out, &diagnostics); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestCLIJSONFailure(t *testing.T) {
	failure := errors.New("scripted failure")
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(context.Context, model.Request) (model.Response, error) { return model.Response{}, failure }), nil
	}})
	var out, diagnostics bytes.Buffer
	err := run(context.Background(), []string{"--model", "fake", "--prompt", "hello", "--json", "--cwd", t.TempDir()}, strings.NewReader(""), &out, &diagnostics)
	if !errors.Is(err, failure) {
		t.Fatalf("got %v", err)
	}
	var result map[string]any
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["model_calls"] != float64(1) || !strings.Contains(result["error"].(string), "scripted failure") {
		t.Fatalf("partial JSON result: %+v", result)
	}
}

func TestCLIDefaultToolsAndUnselectedSkills(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "skills/ambient/SKILL.md", "---\nname: ambient\ndescription: Ambient skill\n---\nprivate")
	writeHarnessFile(t, dir, "agents/unused.md", "---\nname: unused\ndescription: Unselected agent\nmodel: {client: fake, id: unused}\n---\nUnused prompt")
	constructed := 0
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		constructed++
		return fakeModel(func(_ context.Context, r model.Request) (model.Response, error) {
			if !reflect.DeepEqual(toolNames(r.Tools()), []string{"bash", "edit", "glob", "read", "search", "write"}) || strings.Contains(r.SystemPrompt(), "Skills are available at skills://") || strings.Contains(r.SystemPrompt(), "Ambient skill") || strings.Contains(r.SystemPrompt(), "Unselected agent") {
				t.Errorf("unexpected default tool or skill exposure: %v", toolNames(r.Tools()))
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "answer"}), StopReason: model.Complete}, nil
		}), nil
	}})
	var out, diagnostics bytes.Buffer
	if err := run(context.Background(), []string{"--model", "test", "--cwd", dir, "--prompt", "hello"}, strings.NewReader(""), &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if constructed != 2 {
		t.Fatalf("constructed %d models; want root and registered child", constructed)
	}
}

func TestCLIConfigAndRootOnlyOverrides(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"selected", "unselected"} {
		writeHarnessFile(t, dir, "skills/"+name+"/SKILL.md", "---\nname: "+name+"\ndescription: "+name+" skill description\n---\nprivate")
	}
	writeHarnessFile(t, dir, "config.yaml", "model:\n  client: baseline\n  id: configured-model\n  max_output_tokens: 99\nsystem_prompt: configured guidance\ntools: [bash]\nskills: [selected]\nsubagents: [reviewer]\n")
	writeHarnessFile(t, dir, "agents/reviewer.md", "---\nname: reviewer\ndescription: Reviews code\nsubagents: []\n---\nReview the supplied code.")
	writeHarnessFile(t, dir, "agents/unused.md", "---\nname: unused\ndescription: Unused specialist\nmodel: {client: unavailable, id: unused}\nsubagents: []\n---\nUnused prompt")
	constructed := map[string]int{}
	rootCalls := 0
	useFactories(t, map[string]func(providerOptions) (model.Model, error){
		"root": func(o providerOptions) (model.Model, error) {
			constructed["root"]++
			if o.model != "root-model" || o.maxOutputTokens != 4096 {
				t.Errorf("root overrides: %+v", o)
			}
			return fakeModel(func(_ context.Context, r model.Request) (model.Response, error) {
				rootCalls++
				if rootCalls != 1 {
					return model.Response{}, errors.New("extra root request")
				}
				if !reflect.DeepEqual(toolNames(r.Tools()), []string{"load_skill", "read", "spawn_agent"}) {
					t.Errorf("tool replacement: %v", toolNames(r.Tools()))
				}
				if strings.Contains(r.SystemPrompt(), "configured guidance") || strings.Contains(r.SystemPrompt(), "unselected skill description") || !strings.Contains(r.SystemPrompt(), "skills://") {
					t.Errorf("prompt or skill selection: %s", r.SystemPrompt())
				}
				return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "answer"}), StopReason: model.Complete}, nil
			}), nil
		},
		"baseline": func(o providerOptions) (model.Model, error) {
			constructed["baseline"]++
			if o.model != "configured-model" || o.maxOutputTokens != 99 {
				t.Errorf("root CLI leaked into child defaults: %+v", o)
			}
			return fakeModel(func(context.Context, model.Request) (model.Response, error) {
				t.Error("declaration started a child")
				return model.Response{}, errors.New("child must not run")
			}), nil
		},
		"unavailable": func(providerOptions) (model.Model, error) {
			constructed["unavailable"]++
			return fakeModel(func(context.Context, model.Request) (model.Response, error) {
				t.Error("unselected child ran inference")
				return model.Response{}, errors.New("unselected child must not run")
			}), nil
		},
	})
	var out, diagnostics bytes.Buffer
	err := run(context.Background(), []string{"--cwd", dir, "--client", "root", "--model", "root-model", "--max-output-tokens", "4096", "--system-prompt", "", "--tool", "read", "--prompt", "hello"}, strings.NewReader(""), &out, &diagnostics)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(constructed, map[string]int{"root": 1, "baseline": 1, "unavailable": 1}) || rootCalls != 1 {
		t.Fatalf("constructed %v; root requests %d", constructed, rootCalls)
	}
}

func TestCLIExplicitEmptyToolsClearConfiguration(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\ntools: [bash]\n")
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(_ context.Context, r model.Request) (model.Response, error) {
			if r.Tools().Len() != 0 {
				t.Errorf("configured tools were not cleared: %+v", r.Tools())
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "answer"}), StopReason: model.Complete}, nil
		}), nil
	}})
	var out, diagnostics bytes.Buffer
	if err := run(context.Background(), []string{"--cwd", dir, "--tool", "", "--prompt", "hello"}, strings.NewReader(""), &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--tool", "", "--tool", "bash"},
		{"--tool", "bash", "--tool", ""},
	} {
		if err := run(context.Background(), args, strings.NewReader(""), &out, &diagnostics); err == nil {
			t.Errorf("accepted mixed empty entries: %v", args)
		}
	}
}

func TestCLIRemovedPathFlags(t *testing.T) {
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		t.Error("removed flag invoked a factory")
		return nil, errors.New("must not construct")
	}})
	for _, name := range []string{"config", "skills-dir"} {
		t.Run(name, func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			err := run(context.Background(), []string{"--model", "fake", "--prompt", "hello", "--" + name, "ignored"}, strings.NewReader(""), &out, &diagnostics)
			if err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
				t.Fatalf("removed path flag: %v", err)
			}
		})
	}
}

func TestCLISandboxIsOffByDefault(t *testing.T) {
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
	step := 0
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(_ context.Context, r model.Request) (model.Response, error) {
			step++
			if step == 1 {
				for _, def := range r.Tools().All() {
					if def.Name() == "execute_code" {
						return model.Response{}, errors.New("execute_code enabled by default")
					}
				}
				return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "host", Name: "bash", Arguments: json.RawMessage(`{"command":"printf default-host"}`)})}}), StopReason: model.ToolCalls}, nil
			}
			if step != 2 || r.Messages().Len() != 3 || r.Messages().At(2).ToolResults().Len() != 1 {
				return model.Response{}, errors.New("unexpected tool history")
			}
			result := r.Messages().At(2).ToolResults().At(0)
			var out struct {
				Stdout   string `json:"stdout"`
				ExitCode int    `json:"exit_code"`
			}
			if result.HasError() || result.Data().Decode(&out) != nil || out.Stdout != "default-host" || out.ExitCode != 0 {
				return model.Response{}, fmt.Errorf("default shell failed: %+v", result)
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
		}), nil
	}})
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"--model", "test", "--cwd", dir, "--prompt", "run host shell"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if step != 2 {
		t.Fatalf("model calls=%d", step)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("container executable invoked: %v", err)
	}
}

func TestCLISandboxOptionsRequireExplicitBackend(t *testing.T) {
	for _, args := range [][]string{
		{"--sandbox-image", "fixture"},
		{"--sandbox-tool", "read"},
		{"--tool", "execute_code"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
				return fakeModel(func(context.Context, model.Request) (model.Response, error) {
					return model.Response{}, errors.New("unexpected inference")
				}), nil
			}})
			command := append([]string{"--model", "test", "--cwd", t.TempDir(), "--prompt", "test"}, args...)
			var stdout, stderr bytes.Buffer
			err := run(t.Context(), command, strings.NewReader(""), &stdout, &stderr)
			if err == nil || !strings.Contains(err.Error(), "sandbox") {
				t.Fatalf("expected sandbox configuration error: %v", err)
			}
		})
	}
}
