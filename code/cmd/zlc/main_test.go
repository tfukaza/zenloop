package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/internal/testfixture"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

type fakeModel func(context.Context, model.Request) (model.Response, error)

func (fakeModel) ModelID() string                                   { return "test" }
func (fakeModel) InputContextWindow(context.Context) (int64, error) { return 128000, nil }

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
	if !strings.Contains(received.SystemPrompt(), "Custom guidance") || strings.Contains(received.SystemPrompt(), "skills://") || strings.Contains(received.SystemPrompt(), "PRIVATE_SKILL_BODY") || strings.Contains(received.SystemPrompt(), "Unselected skill") {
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
	if !errors.Is(err, failure) || strings.Count(err.Error(), failure.Error()) != 1 {
		t.Fatalf("got %v", err)
	}
	var result map[string]any
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	message, _ := result["error"].(string)
	if result["model_calls"] != float64(1) || strings.Count(message, failure.Error()) != 1 {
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
				if strings.Contains(r.SystemPrompt(), "configured guidance") || strings.Contains(r.SystemPrompt(), "unselected skill description") || strings.Contains(r.SystemPrompt(), "skills://") {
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

func TestCLISystemPromptSectionsReplaceConfiguredSections(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\nname: catalog-fixture-agent\nsystem_prompt: Fixture guidance\nsystem_prompt_sections: [skills]\ntools: []\ndeferred_tools: [{name: read, mode: suggested}]\nskills: [fixture-catalog-skill]\n")
	writeHarnessFile(t, dir, "skills/fixture-catalog-skill/SKILL.md", "---\nname: fixture-catalog-skill\ndescription: Fixture skill\n---\nPRIVATE")
	for _, tc := range []struct {
		name      string
		overrides []string
		identity  bool
		skill     bool
		wantError bool
	}{
		{name: "configured", skill: true},
		{name: "replace", overrides: []string{"--system-prompt-section", "identity"}, identity: true},
		{name: "obsolete section", overrides: []string{"--system-prompt-section", "deferred_tools"}, wantError: true},
		{name: "clear", overrides: []string{"--system-prompt-section", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
				return fakeModel(func(_ context.Context, r model.Request) (model.Response, error) {
					var text strings.Builder
					text.WriteString(r.SystemPrompt())
					for _, message := range r.Messages().All() {
						text.WriteByte('\n')
						text.WriteString(message.Text())
					}
					value := text.String()
					if strings.Contains(value, "catalog-fixture-agent") != tc.identity ||
						!strings.Contains(value, "read") ||
						strings.Contains(value, "fixture-catalog-skill") != tc.skill ||
						strings.Contains(value, "PRIVATE") {
						t.Errorf("unexpected startup context: %s", value)
					}
					return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "answer"}), StopReason: model.Complete}, nil
				}), nil
			}})
			var out, diagnostics bytes.Buffer
			args := append([]string{"--cwd", dir, "--prompt", "hello"}, tc.overrides...)
			err := run(context.Background(), args, strings.NewReader(""), &out, &diagnostics)
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), `unknown system prompt section "deferred_tools"`) {
					t.Fatalf("obsolete startup section error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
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

type taskEndWriter struct {
	once sync.Once
	done chan struct{}
}

func (w *taskEndWriter) Write(data []byte) (int, error) {
	var record struct {
		Kind string `json:"kind"`
		Data struct {
			Operation struct {
				Kind string `json:"kind"`
			} `json:"operation"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return 0, fmt.Errorf("decode task completion diagnostic: %w", err)
	}
	if record.Kind == "span.completed" && record.Data.Operation.Kind == "task" {
		w.once.Do(func() { close(w.done) })
	}
	return len(data), nil
}

func TestCLIWaitsForBackgroundAndAggregatesChildTasks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: root}\nsubagents: [reviewer]\n")
	writeHarnessFile(t, dir, "agents/reviewer.md", "---\nname: reviewer\ndescription: Reviews code\nmodel: {id: child}\nsubagents: []\ntools: []\n---\n")
	childRelease := make(chan struct{})
	defer func() {
		select {
		case <-childRelease:
		default:
			close(childRelease)
		}
	}()
	var rootCalls, childCalls atomic.Int32
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(options providerOptions) (model.Model, error) {
		if options.model == "child" {
			return fakeModel(func(c context.Context, _ model.Request) (model.Response, error) {
				childCalls.Add(1)
				select {
				case <-childRelease:
				case <-c.Done():
					return model.Response{}, c.Err()
				}
				return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "child done"}), StopReason: model.Complete, Usage: model.Usage{InputTokens: 7, OutputTokens: 11, TotalTokens: 18}}, nil
			}), nil
		}
		return fakeModel(func(_ context.Context, request model.Request) (model.Response, error) {
			n := rootCalls.Add(1)
			response := model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant}), StopReason: model.Complete, Usage: model.Usage{InputTokens: 2, OutputTokens: 3, TotalTokens: 5}}
			if n == 1 {
				args, _ := json.Marshal(map[string]any{"command": "while ! test -f release; do sleep 0.01; done; printf 'test done'", "background": true})
				response.StopReason = model.ToolCalls
				message := response.Message.Input()
				message.ToolCalls = []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "tests", Name: "bash", Arguments: args}), model.NewToolCall(model.ToolCallInput{ID: "review", Name: "spawn_agent", Arguments: json.RawMessage(`{"name":"reviewer","instruction":"Review the change"}`)})}
				response.Message = model.NewMessage(message)
				return response, nil
			}
			text := ""
			for _, message := range request.Messages().All() {
				if message.Role() == model.User {
					text += message.Text()
				}
			}
			message := response.Message.Input()
			message.Text = "preliminary"
			if strings.Contains(string(text), "test done") && strings.Contains(string(text), "child done") {
				message.Text = "final answer"
			}
			response.Message = model.NewMessage(message)
			return response, nil
		}), nil
	}})
	var stdout bytes.Buffer
	events := &taskEndWriter{done: make(chan struct{})}
	finished := make(chan error, 1)
	go func() {
		finished <- run(ctx, []string{"--cwd", dir, "--prompt", "test and review", "--json", "--verbose", "--max-background-tools", "1", "--max-subagent-tasks", "1"}, strings.NewReader(""), &stdout, events)
	}()
	select {
	case <-events.done:
	case <-ctx.Done():
		t.Fatal("parent task never completed")
	}
	select {
	case err := <-finished:
		t.Fatalf("CLI returned while background work was blocked: %v", err)
	default:
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), []byte("go"), 0600); err != nil {
		t.Fatal(err)
	}
	close(childRelease)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("CLI did not settle background work")
	}
	var result sdk.TaskResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	calls := int(rootCalls.Load())
	if result.Text != "final answer" || childCalls.Load() != 1 || result.ModelCalls != calls+1 || result.ToolCalls != 2 || result.Usage.InputTokens != int64(calls*2+7) || result.Usage.TotalTokens != int64(calls*5+18) {
		t.Fatalf("aggregate: %+v rootcalls=%d childcalls=%d", result, calls, childCalls.Load())
	}
}

func TestCLIRejectsInvalidWorkLimits(t *testing.T) {
	for _, name := range []string{"--max-background-tools", "--max-subagent-tasks"} {
		t.Run(name, func(t *testing.T) {
			var out, errout bytes.Buffer
			err := run(t.Context(), []string{name, "-1", "--prompt", "unused"}, strings.NewReader(""), &out, &errout)
			if err == nil || !strings.Contains(fmt.Sprint(err), "positive") {
				t.Fatalf("invalid limit: %v", err)
			}
		})
	}
}

func TestCLIInteractiveBannerRequiresTerminal(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"banner", "--interactive"}, strings.NewReader("q"), &out, io.Discard); err == nil || out.Len() != 0 {
		t.Fatalf("accepted redirected terminal: %v, %q", err, out.String())
	}
	if err := run(context.Background(), []string{"banner", "--help"}, nil, &out, io.Discard); err != nil || !strings.Contains(out.String(), "--interactive") {
		t.Fatalf("help missing interactive option: %v, %q", err, out.String())
	}
}

func TestCLIBanner(t *testing.T) {
	useFactories(t, nil)
	var out, diagnostics bytes.Buffer
	if err := run(context.Background(), []string{"banner"}, nil, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	plain := out.String()
	rows := strings.Split(strings.TrimSuffix(plain, "\n"), "\n")
	if len(rows) != 19 || !strings.HasSuffix(plain, "\n") {
		t.Fatalf("expected 19 newline-terminated rows, got %d", len(rows))
	}
	for _, row := range rows {
		if utf8.RuneCountInString(row) != 80 {
			t.Fatalf("row width = %d, want 80", utf8.RuneCountInString(row))
		}
		for _, char := range row {
			if !strings.ContainsRune(" ░▒▓█ZenLoop.,:`'", char) {
				t.Fatalf("unexpected glyph or control character: %q", char)
			}
		}
	}
	const title = "Z   e   n   L   o   o   p"
	if strings.Count(plain, title) != 1 || string([]rune(rows[9])[27:52]) != title {
		t.Fatalf("wordmark is not centered: %q", rows[9])
	}
	if diagnostics.Len() != 0 {
		t.Fatalf("unexpected diagnostics: %s", &diagnostics)
	}
	for _, args := range [][]string{{"banner", "extra"}, {"banner", "--color"}} {
		var rejected bytes.Buffer
		if err := run(context.Background(), args, nil, &rejected, io.Discard); err == nil || rejected.Len() != 0 {
			t.Fatalf("accepted arguments or wrote output: %v, %v", args, err)
		}
	}
}

func TestCLIClientEndpointOverride(t *testing.T) {
	compiled := false
	for _, p := range code.Providers() {
		compiled = compiled || p == "openai"
	}
	if !compiled {
		t.Skip("OpenAI not compiled")
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/custom/responses" || r.Header.Get("Authorization") != "Bearer test" {
			t.Error("wrong client endpoint or authentication")
		}
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("OPENAI_API_KEY", "test")
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "compaction: {enabled: false}\n")
	var out, stderr bytes.Buffer
	err := run(t.Context(), []string{"--cwd", dir, "--client", "openai", "--model", "test", "--base-url", server.URL + "/custom", "--tool", "", "--prompt", "hello"}, bytes.NewReader(nil), &out, &stderr)
	if err != nil || calls.Load() != 1 {
		t.Fatalf("override: %v calls=%d", err, calls.Load())
	}
}

type unreadablePromptInput struct{}

func (unreadablePromptInput) Read([]byte) (int, error) { panic("explicit prompt must not read stdin") }

func TestHeadlessPromptSources(t *testing.T) {
	for _, tc := range []struct {
		name        string
		args        []string
		input, want string
		json        bool
	}{
		{name: "short", args: []string{"-p", "short task"}, want: "short task"},
		{name: "long", args: []string{"--prompt", "long task"}, want: "long task"},
		{name: "stdin", input: "piped task\n", want: "piped task\n"},
		{name: "json stdin", args: []string{"--json"}, input: "json task", want: "json task", json: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\n")
			calls := 0
			useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
				return fakeModel(func(_ context.Context, r model.Request) (model.Response, error) {
					calls++
					if calls != 1 || r.Messages().Len() != 1 || r.Messages().At(0).Text() != tc.want {
						t.Errorf("unexpected request: calls=%d messages=%v", calls, r.Messages())
					}

					if !strings.Contains(r.SystemPrompt(), code.DefaultSystemPrompt) {
						t.Errorf("default prompt: %s", r.SystemPrompt())
					}
					return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
				}), nil
			}})
			var out, diagnostics bytes.Buffer
			input := io.Reader(strings.NewReader(tc.input))
			if tc.want != tc.input {
				input = unreadablePromptInput{}
			}
			if err := run(t.Context(), tc.args, input, &out, &diagnostics); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatalf("calls=%d", calls)
			}
			if tc.json {
				var result sdk.TaskResult
				if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Text != "done" {
					t.Fatalf("JSON=%s error=%v", out.String(), err)
				}
			} else if out.String() != "done\n" {
				t.Fatalf("stdout=%q", out.String())
			}
			for _, sensitive := range []string{strings.TrimSpace(tc.want), "You are ZenLoop", `"done"`} {
				if strings.Contains(diagnostics.String(), sensitive) {
					t.Errorf("default diagnostics leaked content %q", sensitive)
				}
			}
			completed := map[string]int{}
			decoder := json.NewDecoder(&diagnostics)
			for {
				var record struct {
					Kind string `json:"kind"`
					Data struct {
						Operation struct {
							Kind string `json:"kind"`
						} `json:"operation"`
						Context struct {
							TraceID string `json:"trace_id"`
							SpanID  string `json:"span_id"`
						} `json:"context"`
						Result struct {
							Outcome string `json:"outcome"`
						} `json:"result"`
					} `json:"data"`
				}
				if err := decoder.Decode(&record); err == io.EOF {
					break
				} else if err != nil {
					t.Fatalf("invalid JSON diagnostic: %v", err)
				}
				if record.Kind == "span.completed" {
					completed[record.Data.Operation.Kind]++
					if record.Data.Context.TraceID == "" || record.Data.Context.SpanID == "" || record.Data.Result.Outcome != "success" {
						t.Errorf("incomplete successful span diagnostic: %+v", record)
					}
				}
			}
			if completed["task"] != 1 || completed["model"] != 1 {
				t.Fatalf("completed diagnostic spans=%v", completed)
			}
		})
	}
}

func TestHeadlessRejectsInvalidInputBeforeSession(t *testing.T) {
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) { t.Fatal("invalid input created model"); return nil, nil }})
	for _, tc := range []struct {
		args []string
		want string
	}{
		{args: []string{"-p", " "}, want: "prompt cannot be empty"},
		{args: []string{"-p="}, want: "prompt cannot be empty"},
		{args: []string{"--prompt="}, want: "prompt cannot be empty"},
		{args: []string{"run", "-p", "task"}, want: "exactly one of agent, team, workflow, or file"},
		{args: []string{"some task"}, want: "zlc --help"},
		{args: []string{"-p", "task", "trailing"}, want: "unexpected arguments"},
		{args: []string{"--json", "some task"}, want: "unexpected arguments"},
		{args: []string{"--unknown"}, want: "flag provided but not defined"},
	} {
		var out, diagnostics bytes.Buffer
		err := run(t.Context(), tc.args, unreadablePromptInput{}, &out, &diagnostics)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("args=%v err=%v", tc.args, err)
		}
		if out.Len() != 0 {
			t.Errorf("unexpected stdout: %s", out.String())
		}
	}
	var out, diagnostics bytes.Buffer
	if err := run(t.Context(), nil, strings.NewReader(" \n"), &out, &diagnostics); err == nil || !strings.Contains(err.Error(), "prompt cannot be empty") {
		t.Fatalf("empty pipe: %v", err)
	}
}

func TestHeadlessConfiguredSystemPrompt(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\nsystem_prompt: Custom project guidance\n")
	calls := 0
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(_ context.Context, r model.Request) (model.Response, error) {
			calls++
			if calls != 1 || !strings.Contains(r.SystemPrompt(), "Custom project guidance") || strings.Contains(r.SystemPrompt(), "You are ZenLoop") {
				t.Errorf("configured prompt overwritten: %q", r.SystemPrompt())
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
		}), nil
	}})
	var out, diagnostics bytes.Buffer
	if err := run(t.Context(), []string{"--cwd", dir, "-p", "task"}, unreadablePromptInput{}, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
}

func TestCLIRetainsDisposableAgentResults(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\ntools: []\ndelete_on_task_end: true\n")
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(context.Context, model.Request) (model.Response, error) {
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "disposable answer"}), StopReason: model.Complete, Usage: model.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5}}, nil
		}), nil
	}})
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"--cwd", dir, "--prompt", "go", "--json"}, &bytes.Buffer{}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v; %s", err, stderr.String())
	}
	var result sdk.TaskResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Text != "disposable answer" || result.ModelCalls != 1 || result.Usage.TotalTokens != 5 {
		t.Fatalf("lost deleted agent result: %+v", result)
	}
}

func TestCLIStructuredOutput(t *testing.T) {
	for _, jsonMode := range []bool{false, true} {
		t.Run(map[bool]string{false: "text", true: "json"}[jsonMode], func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, "config.yaml", "tools: []\ncompaction: {enabled: false}\noutput_schema: {type: object, properties: {answer: {type: integer}}, required: [answer]}\n")
			calls := 0
			useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
				return fakeModel(func(_ context.Context, req model.Request) (model.Response, error) {
					calls++
					if calls != 1 || req.Tools().Len() != 1 || req.Tools().At(0).Name() != "submit_result" {
						return model.Response{}, errors.New("unexpected CLI request")
					}
					return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "result", Name: "submit_result", Arguments: json.RawMessage(`{"answer":9007199254740993}`)})}})}, nil
				}), nil
			}})
			args := []string{"--cwd", dir, "--model", "test", "--prompt", "question"}
			if jsonMode {
				args = append(args, "--json")
			}
			var out, diag bytes.Buffer
			if err := run(t.Context(), args, strings.NewReader(""), &out, &diag); err != nil {
				t.Fatal(err)
			}
			const want = `{"answer":9007199254740993}`
			if jsonMode {
				var r sdk.TaskResult
				if err := json.Unmarshal(out.Bytes(), &r); err != nil {
					t.Fatal(err)
				}
				if string(r.Output) != want || r.Text != want || r.StopReason != model.Complete {
					t.Fatalf("CLI result: %s", out.String())
				}
			} else if strings.TrimSpace(out.String()) != want {
				t.Fatalf("CLI text: %s", out.String())
			}
		})
	}
}
