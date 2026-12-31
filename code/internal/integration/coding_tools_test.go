package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/internal/testfixture"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestCodingToolsReadEditSearch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package sample\nvar old = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	step := 0
	m := scriptedModel(func(_ context.Context, r model.Request) (model.Response, error) {
		step++
		if step == 1 {
			names := make([]string, r.Tools().Len())
			for i, d := range r.Tools().All() {
				names[i] = d.Name()
			}
			sort.Strings(names)
			if !reflect.DeepEqual(names, []string{"bash", "edit", "glob", "read", "search", "write"}) {
				return model.Response{}, fmt.Errorf("default roster: %v", names)
			}
		}
		request := func(name string, input any) model.Response {
			raw, _ := json.Marshal(input)
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: fmt.Sprint(step), Name: name, Arguments: raw})}}), StopReason: model.ToolCalls}
		}
		var data json.RawMessage
		if step > 1 {
			results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
			if results.Len() != 1 || results.At(0).HasError() {
				return model.Response{}, fmt.Errorf("tool results: %+v", results)
			}
			data = json.RawMessage(results.At(0).Data().String())
		}
		switch step {
		case 1:
			return request("read", map[string]any{"path": "main.go", "start_line": 2, "end_line": 2}), nil
		case 2:
			var out struct{ Text string }
			if err := json.Unmarshal(data, &out); err != nil {
				return model.Response{}, err
			}
			if out.Text != "2: var old = 1\n" {
				return model.Response{}, fmt.Errorf("read: %s", data)
			}
			return request("edit", map[string]any{"path": "main.go", "old_string": "var old = 1", "new_string": "var updated = 2"}), nil
		case 3:
			return request("search", map[string]any{"pattern": "updated", "glob": "**/*.go"}), nil
		case 4:
			var out struct {
				Matches []struct {
					Path string
					Line int
					Text string
				}
			}
			if err := json.Unmarshal(data, &out); err != nil {
				return model.Response{}, err
			}
			if len(out.Matches) != 1 || out.Matches[0].Path != "main.go" || out.Matches[0].Line != 2 || out.Matches[0].Text != "var updated = 2" {
				return model.Response{}, fmt.Errorf("search: %s", data)
			}
			return request("glob", map[string]any{"pattern": "**/*.go"}), nil
		case 5:
			var out struct{ Paths []string }
			if err := json.Unmarshal(data, &out); err != nil {
				return model.Response{}, err
			}
			if !reflect.DeepEqual(out.Paths, []string{"main.go"}) {
				return model.Response{}, fmt.Errorf("glob: %s", data)
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
		default:
			return model.Response{}, fmt.Errorf("unexpected request %d", step)
		}
	})
	disabled := false
	loaded, err := codeyaml.LoadSession(ctx, codeyaml.SessionConfig{WorkingDir: dir, Model: m, RootOverrides: agentrecipe.AgentConfigUpdate{Compaction: agentrecipe.CompactionOverrides{Enabled: &disabled}}})
	if err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewSession(ctx, loaded.Root, loaded.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	err = session.Start("update the variable")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if step != 5 {
		t.Fatalf("requests=%d", step)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "main.go")); err != nil || string(got) != "package sample\nvar updated = 2\n" {
		t.Fatalf("file=%q err=%v", got, err)
	}
}

func TestHostCatalogEditsCanBeRefreshedAndInvoked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	for _, directory := range []string{".zenloop/agents", ".agents/skills/review"} {
		if err := os.MkdirAll(filepath.Join(dir, directory), 0700); err != nil {
			t.Fatal(err)
		}
	}
	config := "model: {id: test}\ncompaction: {enabled: false}\ntools: [write, reload, wait_agent]\n"
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(testfixture.RootYAML(config)), 0600); err != nil {
		t.Fatal(err)
	}
	const agentFile = "---\nname: reviewer\ndescription: File reviewer\ntools: []\nskills: []\nsubagents: []\n---\nReturn CHILD-FROM-FILE."
	const skillFile = "---\nname: review\ndescription: File review guidance\n---\nSKILL-FROM-FILE"
	call := func(id, name string, arguments any) model.ToolCall {
		raw, _ := json.Marshal(arguments)
		return model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: raw})
	}
	batch := func(calls ...model.ToolCall) model.Response {
		return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: calls})}
	}
	var childCalls atomic.Int32
	child := scriptedModel(func(_ context.Context, r model.Request) (model.Response, error) {
		childCalls.Add(1)
		if !strings.Contains(r.SystemPrompt(), "CHILD-FROM-FILE") {
			return model.Response{}, errors.New("child was not loaded from its written definition")
		}
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "CHILD-FROM-FILE"})}, nil
	})
	step := 0
	var originalPrompt string
	catalogKeys := []string{"agents/definition/reviewer", "skills/review"}
	root := scriptedModel(func(_ context.Context, r model.Request) (model.Response, error) {
		step++
		if step == 1 {
			originalPrompt = r.SystemPrompt()
		} else if r.SystemPrompt() != originalPrompt {
			return model.Response{}, errors.New("catalog refresh changed system guidance")
		}
		counts := make(map[string]int)
		for _, message := range r.Messages().All() {
			for _, key := range catalogKeys {
				if strings.Contains(message.Text(), `key="`+key+`"`) {
					counts[key]++
				}
			}
			for _, result := range message.ToolResults().All() {
				if result.HasError() {
					return model.Response{}, fmt.Errorf("tool %s failed: %s", result.Name(), result.Error().Message)
				}
			}
		}
		want := 0
		if step >= 3 {
			want = 1
		}
		for _, key := range catalogKeys {
			if counts[key] != want {
				return model.Response{}, fmt.Errorf("%s appeared %d times at step %d, want %d", key, counts[key], step, want)
			}
			for _, notice := range r.RequestOnlyMessages().All() {
				if strings.Contains(notice.Text(), key) {
					return model.Response{}, fmt.Errorf("%s arrived as a temporary notice", key)
				}
			}
		}
		switch step {
		case 1:
			for path, content := range map[string]string{
				".zenloop/agents/reviewer.md":    agentFile,
				".agents/skills/review/SKILL.md": skillFile,
				".zenloop/config.yaml":           testfixture.RootYAML(config + "subagents: [reviewer]\nskills: [review]\n"),
			} {
				if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0600); err != nil {
					return model.Response{}, err
				}
			}
			return batch(call("ordinary-file", "write", map[string]string{"path": "note.md", "content": "ordinary"})), nil
		case 2:
			if r.Messages().At(r.Messages().Len()-1).ToolResults().Len() != 1 {
				return model.Response{}, errors.New("missing ordinary write result")
			}
			return batch(call("refresh", "reload", map[string]any{})), nil
		case 3:
			for _, message := range r.Messages().All() {
				if strings.Contains(message.Text(), "SKILL-FROM-FILE") {
					return model.Response{}, errors.New("skill body was exposed before loading")
				}
			}
			return batch(call("spawn", "spawn_agent", map[string]string{"name": "reviewer", "instruction": "Review"}), call("skill", "load_skill", map[string]string{"name": "review"})), nil
		case 4:
			var taskID string
			foundSkill := false
			for _, message := range r.Messages().All() {
				for _, result := range message.ToolResults().All() {
					if result.Name() == "spawn_agent" {
						var ack struct {
							AgentID string `json:"agent_id"`
						}
						if err := result.Data().Decode(&ack); err != nil {
							return model.Response{}, err
						}
						taskID = ack.AgentID
					}
					if result.Name() == "load_skill" {
						foundSkill = true
						var loaded skill.LoadResult
						if err := result.Data().Decode(&loaded); err != nil || !strings.Contains(loaded.Instructions, "SKILL-FROM-FILE") {
							return model.Response{}, errors.New("written skill instructions were not returned")
						}
					}
				}
			}
			if taskID == "" || !foundSkill {
				return model.Response{}, errors.New("spawn did not return a task")
			}
			return batch(call("wait", "wait_agent", map[string]string{"agent_id": taskID})), nil
		case 5:
			joined := ""
			for _, message := range r.Messages().All() {
				joined += message.Text()
			}
			if !strings.Contains(joined, "CHILD-FROM-FILE") {
				return model.Response{}, errors.New("child completion did not reach the parent")
			}
			return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "Verified both written catalogs"})}, nil
		default:
			return model.Response{}, errors.New("unexpected extra model request")
		}
	})
	session, err := codeyaml.NewSession(ctx, codeyaml.SessionConfig{WorkingDir: dir, Model: root, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return child, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	err = session.Start("Create and use a reviewer and skill")
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.Wait(ctx)
	if err != nil || result.Text != "Verified both written catalogs" || childCalls.Load() != 1 {
		t.Fatalf("result=%+v error=%v child calls=%d", result, err, childCalls.Load())
	}
	if err := session.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	records := make(map[string]int)
	for _, entry := range session.ContextWindow().All() {
		if entry.Kind == sdk.RuntimeContextKind {
			records[entry.Runtime.Key]++
		}
	}
	for _, key := range catalogKeys {
		if records[key] != 1 {
			t.Errorf("durable %s records = %d, want 1", key, records[key])
		}
	}
}

type scriptedModel func(context.Context, model.Request) (model.Response, error)

func (scriptedModel) ModelID() string { return "test" }

func (f scriptedModel) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

func TestSkillToWrittenArtifact(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix script")
	}
	dir := t.TempDir()
	if err := os.CopyFS(filepath.Join(dir, "skills"), os.DirFS("testdata/skills")); err != nil {
		t.Fatal(err)
	}
	step := 0
	var reference, scriptOutput string
	m := scriptedModel(func(ctx context.Context, r model.Request) (model.Response, error) {
		step++
		var previous string
		if step > 1 {
			results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
			if results.Len() != 1 || (results.At(0).HasError()) {
				return model.Response{}, fmt.Errorf("tool failed: %+v", results)
			}
			previous = results.At(0).Data().String()
		}
		request := func(name string, args any) model.Response {
			raw, _ := json.Marshal(args)
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: fmt.Sprint(step), Name: name, Arguments: raw})}}), StopReason: model.ToolCalls}
		}
		switch step {
		case 1:
			return request("load_skill", map[string]string{"name": "write-greeting"}), nil
		case 2:
			if !strings.Contains(previous, "scripts/greet.sh") {
				return model.Response{}, fmt.Errorf("skill instructions not loaded")
			}
			return request("read", map[string]string{"path": "skills/write-greeting/references/greeting.txt"}), nil
		case 3:
			var output tool.TextResult
			if err := json.Unmarshal([]byte(previous), &output); err != nil {
				return model.Response{}, err
			}
			if output.Text != "1: Hello from ZenLoop's reference file.\n" {
				return model.Response{}, fmt.Errorf("numbered reference: %q", output.Text)
			}
			reference = strings.TrimPrefix(output.Text, "1: ")
			return request("bash", map[string]string{"command": "sh skills/write-greeting/scripts/greet.sh"}), nil
		case 4:
			var output shell.ShellOutput
			if err := json.Unmarshal([]byte(previous), &output); err != nil {
				return model.Response{}, err
			}
			scriptOutput = output.Stdout
			return request("write", map[string]string{"path": "greeting.txt", "content": reference + scriptOutput}), nil
		case 5:
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "Wrote greeting.txt"}), StopReason: model.Complete}, nil
		default:
			return model.Response{}, fmt.Errorf("unexpected model call %d", step)
		}
	})
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	skills, discoverErr := skill.Discover(t.Context(), files, "skills")
	closeErr := files.Close()
	if discoverErr != nil || closeErr != nil {
		t.Fatalf("discover: %v, close: %v", discoverErr, closeErr)
	}
	a, err := sdk.NewSession(context.Background(), &sdk.Agent{Skills: skills, Tools: []tool.Tool{filetools.ReadFile{}, filetools.WriteFile{}, shell.Shell{}}, Callbacks: sdk.AgentCallbacks{}, Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	err = a.Start("write a greeting")
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.Wait(context.Background())
	if err != nil || result.ToolCalls != 4 || result.ModelCalls != 5 {
		t.Fatalf("%+v, %v", result, err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "greeting.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "Hello from ZenLoop's reference file.\nHello from the skill script.\n" {
		t.Fatalf("artifact: %s", body)
	}
}

func TestInceptionSessionUsesSystemRole(t *testing.T) {
	var requests atomic.Int32
	var preparedPrompt atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var body struct {
			Messages []struct{ Role, Content string }
			Tools    []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			http.Error(w, "bad JSON", http.StatusBadRequest)
			return
		}
		if len(body.Messages) != 2 || body.Messages[0].Role != "system" || body.Messages[0].Content != preparedPrompt.Load() || body.Messages[1].Role != "user" || body.Messages[1].Content != "user task" {
			t.Errorf("system prompt was not sent as a separate system message: %+v", body.Messages)
		} else {
			assertNativeSystemPrompt(t, body.Messages[0].Content, "behavioral guidance")
		}
		if len(body.Tools) != 1 {
			t.Errorf("native tools missing: %s", body.Tools)
		}
		fmt.Fprint(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}]}`)
	}))
	defer server.Close()
	m, err := bindInceptionModel(inception.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: server.URL, HTTPClient: server.Client()}, inception.ModelConfig{Model: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := sdk.NewSession(ctx, &sdk.Agent{

		Tools: []tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "echo", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}}},
		Callbacks: sdk.AgentCallbacks{
			SystemPrompt: sdk.StaticSystemPrompt("behavioral guidance"),
			BeforeModel: []sdk.BeforeModelCallback{func(ctx sdk.ModelRequestContext) error {
				preparedPrompt.Store(ctx.Request.Request().SystemPrompt())
				return nil
			}},
		}, Parameters: agentctx.AgentParameters{Model: m},
	}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	err = session.Start("user task")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
}
