package sdk_test

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// promptSections checks section boundaries independently of the renderer and
// collects decoded text without depending on the sections' nested markup.
func promptSections(prompt string) (map[string]string, error) {
	decoder := xml.NewDecoder(strings.NewReader("<root>" + prompt + "</root>"))
	want := []string{"system-prompt", "system-metadata", "tools", "skills", "agent-identity"}
	sections := make(map[string]string)
	depth, index := 0, 0
	section := ""
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch token := token.(type) {
		case xml.StartElement:
			if depth == 1 {
				if index >= len(want) || token.Name.Local != want[index] || token.Name.Space != "" {
					return nil, fmt.Errorf("unexpected section %q at index %d", token.Name.Local, index)
				}
				section = token.Name.Local
				sections[section] = ""
				index++
			}
			depth++
		case xml.EndElement:
			depth--
			if depth == 1 {
				section = ""
			}
		case xml.CharData:
			if section != "" {
				sections[section] += string(token)
			} else if strings.TrimSpace(string(token)) != "" {
				return nil, fmt.Errorf("text outside prompt sections")
			}
		}
	}
	if index != len(want) {
		return nil, fmt.Errorf("got %d sections, want %d", index, len(want))
	}
	return sections, nil
}

func newPromptSession(t *testing.T, workingDir string, setup sdk.Agent) (*sdk.Session, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	session, err := sdk.NewSession(ctx, &setup, sdk.SessionConfig{WorkingDir: workingDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelClose()
		if err := session.Close(closeCtx); err != nil {
			t.Errorf("close session: %v", err)
		}
	})
	return session, ctx
}

func TestPromptMetadataDefaultReplacementAndExtension(t *testing.T) {
	for _, mode := range []string{"default", "replacement", "extension", "suppressed"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			var metadata sdk.SystemMetadataCallback
			switch mode {
			case "replacement":
				metadata = func(sdk.PromptContext) (string, error) { return "custom metadata", nil }
			case "extension":
				metadata = func(ctx sdk.PromptContext) (string, error) {
					text, err := sdk.DefaultSystemMetadata(ctx)
					return text + "\ncustom metadata", err
				}
			case "suppressed":
				metadata = func(sdk.PromptContext) (string, error) { return "", nil }
			}
			session, ctx := newPromptSession(t, dir, sdk.Agent{
				Name:      "reviewer & owner",
				Callbacks: sdk.AgentCallbacks{SystemMetadata: metadata}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
					sections, err := promptSections(request.SystemPrompt())
					if err != nil {
						return model.Response{}, err
					}
					for _, name := range []string{"system-prompt", "tools", "skills"} {
						if strings.TrimSpace(sections[name]) != "" {
							return model.Response{}, fmt.Errorf("unexpected content in %s: %q", name, sections[name])
						}
					}
					text := strings.TrimSpace(sections["system-metadata"])
					if mode == "default" || mode == "extension" {
						if !strings.Contains(string(text), dir) || !strings.Contains(string(text), "reviewer & owner") {
							return model.Response{}, fmt.Errorf("missing default metadata: %q", text)
						}
					}
					if mode == "replacement" && text != "custom metadata" || mode == "suppressed" && text != "" {
						return model.Response{}, fmt.Errorf("metadata did not replace the default: %q", text)
					}
					if mode == "extension" && strings.Count(text, "custom metadata") != 1 {
						return model.Response{}, fmt.Errorf("metadata extension: %q", text)
					}
					if request.Messages().Len() != 1 || request.Messages().At(0).Role() != model.User || request.Messages().At(0).Text() != "task" {
						return model.Response{}, fmt.Errorf("system prompt entered conversation history: %+v", request.Messages())
					}
					return completion("done"), nil
				})},
			})
			if _, err := runSession(session, ctx, "task"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPromptMetadataErrorsAndCancellationStopRequest(t *testing.T) {
	for _, mode := range []string{"error", "canceled with nil error"} {
		t.Run(mode, func(t *testing.T) {
			failure := errors.New("metadata unavailable")
			entered := make(chan struct{})
			session, ctx := newPromptSession(t, "", sdk.Agent{
				Callbacks: sdk.AgentCallbacks{
					SystemMetadata: func(ctx sdk.PromptContext) (string, error) {
						if mode == "error" {
							return "", failure
						}
						close(entered)
						<-ctx.Done()
						return "ignored", nil
					},
					OnEvent: []sdk.EventCallback{func(ctx sdk.EventContext) {
						if mode != "error" && ctx.Event.Kind == sdk.TaskEnd && !errors.Is(ctx.Err(), context.Canceled) {
							t.Error("final event lost the canceled run context")
						}
					}},
				}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
					t.Error("provider called after metadata failure")
					return completion("unexpected"), nil
				})},
			})
			run, err := sdk.StartTaskForTest(session, "task")
			if err != nil {
				t.Fatal(err)
			}
			want := failure
			if mode != "error" {
				awaitSignal(t, entered, "metadata callback")
				run.Cancel()
				want = context.Canceled
			}
			result, err := run.Wait(ctx)
			if !errors.Is(err, want) || result.ModelCalls != 0 {
				t.Fatalf("metadata failure: %+v, %v", result, err)
			}
			if session.History().Len() != 1 {
				t.Fatal("metadata failure changed the retained conversation")
			}
		})
	}
}

func TestPromptWorkingDirectoryResolution(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	relative, err := filepath.Rel(cwd, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, configured, want string }{
		{"omitted", "", cwd},
		{"relative", relative, dir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session, ctx := newPromptSession(t, tc.configured, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
				sections, err := promptSections(request.SystemPrompt())
				if err != nil || !strings.Contains(sections["system-metadata"], tc.want) || strings.Contains(sections["system-metadata"], "Agent definition:") {
					return model.Response{}, fmt.Errorf("unnamed agent metadata: %q, %v", request.SystemPrompt(), err)
				}
				return completion("done"), nil
			})},
			})
			if filepath.Clean(session.WorkingDir()) != filepath.Clean(tc.want) {
				t.Fatalf("working directory = %q, want %q", session.WorkingDir(), tc.want)
			}
			if _, err := runSession(session, ctx, "task"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPromptStaticSectionsReflectRegisteredCapabilities(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "example")
	if err := os.MkdirAll(skillDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: example\ndescription: 'Use <literal> & references'\n---\nPRIVATE_SKILL_BODY\n"), 0600); err != nil {
		t.Fatal(err)
	}
	definition := spec("z_tool")
	definition.Description = "Read <literal> & preserve exact integers"
	definition.Parameters = map[string]any{"type": "object", "required": []string{"value"}, "additionalProperties": false,
		"properties": map[string]any{"value": map[string]any{"type": "integer", "minimum": json.Number("9007199254740993")}}}
	var firstPrompt string
	calls := 0
	session, ctx := newPromptSession(t, dir, sdk.Agent{
		Skills: []skill.Definition{{Name: "example", Description: "Use <literal> & references", Path: "skills/example/SKILL.md"}},
		Tools: []tool.Tool{tooltest.Fixture{Spec: definition}, tooltest.Fixture{Spec: spec("a_tool"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			return tool.Text("ok"), nil
		}}},
		Callbacks: sdk.AgentCallbacks{
			SystemPrompt: func(sdk.PromptContext) (string, error) {
				return fmt.Sprintf("guidance-%d", calls+1), nil
			},
			SystemMetadata: func(sdk.PromptContext) (string, error) {
				return fmt.Sprintf("metadata-%d", calls+1), nil
			},
		}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
			calls++
			sections, err := promptSections(request.SystemPrompt())
			if err != nil {
				return model.Response{}, err
			}
			if strings.TrimSpace(sections["system-prompt"]) != fmt.Sprintf("guidance-%d", calls) {
				return model.Response{}, fmt.Errorf("guidance was not recomputed: %q", sections["system-prompt"])
			}
			if strings.TrimSpace(sections["system-metadata"]) != fmt.Sprintf("metadata-%d", calls) {
				return model.Response{}, fmt.Errorf("metadata was not recomputed: %q", sections["system-metadata"])
			}
			text := sections["tools"]
			for _, required := range []string{"z_tool", "a_tool", "Read <literal> & preserve exact integers", "properties", "value", "minimum", "9007199254740993", "additionalProperties"} {
				if !strings.Contains(string(text), required) {
					return model.Response{}, fmt.Errorf("tool prompt omitted %q: %s", required, text)
				}
			}
			if strings.Index(text, "z_tool") >= strings.Index(text, "a_tool") {
				return model.Response{}, errors.New("tool registration order changed")
			}
			if request.Tools().Len() != 3 || request.Tools().At(0).Name() != "z_tool" || request.Tools().At(1).Name() != "a_tool" || request.Tools().At(2).Name() != "load_skill" {
				return model.Response{}, fmt.Errorf("native tools changed: %+v", request.Tools())
			}
			native, err := json.Marshal(request.Tools().At(0).Parameters())
			if err != nil || !strings.Contains(string(native), "9007199254740993") {
				return model.Response{}, fmt.Errorf("native schema lost exact integer: %s, %v", native, err)
			}
			var rendered struct {
				Parameters []string `xml:"tools>tool>parameters"`
			}
			if err := xml.Unmarshal([]byte("<root>"+request.SystemPrompt()+"</root>"), &rendered); err != nil || len(rendered.Parameters) != 3 {
				return model.Response{}, fmt.Errorf("rendered tool schemas: %+v, %v", rendered, err)
			}
			var promptSchema, nativeSchema map[string]any
			if err := json.Unmarshal([]byte(rendered.Parameters[0]), &promptSchema); err != nil {
				return model.Response{}, fmt.Errorf("invalid prompt argument schema: %w", err)
			}
			if err := json.Unmarshal(native, &nativeSchema); err != nil || !reflect.DeepEqual(promptSchema, nativeSchema) {
				return model.Response{}, fmt.Errorf("prompt schema differs from native schema: %s, %v", rendered.Parameters[0], err)
			}
			if !strings.Contains(sections["skills"], "example") || !strings.Contains(sections["skills"], "Use <literal> & references") {
				return model.Response{}, fmt.Errorf("skill metadata missing: %s", sections["skills"])
			}
			if strings.Contains(request.SystemPrompt(), "PRIVATE_SKILL_BODY") || strings.Contains(sections["skills"], dir) {
				return model.Response{}, errors.New("skill body or path entered the prompt")
			}
			if calls == 1 {
				firstPrompt = sections["tools"] + sections["skills"]
				return batch(call("first", "a_tool")), nil
			}
			if calls != 2 || firstPrompt != sections["tools"]+sections["skills"] {
				return model.Response{}, errors.New("static sections changed during execution")
			}
			return completion("done"), nil
		})},
	})
	definition.Parameters["properties"].(map[string]any)["value"].(map[string]any)["minimum"] = 0
	if _, err := runSession(session, ctx, "task"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("model calls = %d, want 2", calls)
	}
}

type promptCountingModel struct {
	generate func(context.Context, model.Request) (model.Response, error)
	count    func(context.Context, model.Request) (model.TokenCount, error)
}

func (promptCountingModel) ModelID() string { return "test" }

func (m promptCountingModel) Generate(ctx context.Context, request model.Request) (model.Response, error) {
	return m.generate(ctx, request)
}

func (m promptCountingModel) CountInputTokens(ctx context.Context, request model.Request) (model.TokenCount, error) {
	return m.count(ctx, request)
}

func TestPromptCallbackOrderContextIsolationAndFinalCounting(t *testing.T) {
	dir := t.TempDir()
	var session *sdk.Session
	var runID string
	var order []string
	var frozen model.Request
	checkAgent := func(ctx context.Context, agent *agentctx.Agent) {
		_, hasDeadline := ctx.Deadline()
		if !hasDeadline || ctx.Err() != nil || agent == nil || agent.Session == nil || agent.ID != session.ID() || agent.Session.ID != session.ID() || agent.Name != "reviewer" || agent.Session.WorkingDir != dir {
			t.Errorf("incorrect callback context: %+v, %v", agent, ctx.Err())
		}
	}
	mutate := func(agent *agentctx.Agent) {
		agent.ID = "mutated"
		agent.Name = "mutated"
		agent.Session.WorkingDir = "mutated"
		agent.Session.ID = "mutated"
	}
	callbacks := sdk.AgentCallbacks{
		PrepareContext: func(ctx sdk.ModelCallContext) (sdk.ContextPreparation, error) {
			checkAgent(ctx, ctx.Agent)
			runID = ctx.TaskID
			order = append(order, "prepare")
			mutate(ctx.Agent)
			return sdk.ContextPreparation{SystemNotices: []string{"temporary notice"}}, nil
		},
		SystemPrompt: func(ctx sdk.PromptContext) (string, error) {
			checkAgent(ctx, ctx.Agent)
			if ctx.TaskID != runID || ctx.ModelCall != 1 || ctx.Messages.Len() != 1 || ctx.Messages.At(0).Text() != "task" {
				t.Error("incorrect prompt context payload")
			}
			order = append(order, "system")
			edited := ctx.Messages.At(0).Input()
			edited.Text = "mutated"
			mutate(ctx.Agent)
			return "guidance", nil
		},
		SystemMetadata: func(ctx sdk.PromptContext) (string, error) {
			checkAgent(ctx, ctx.Agent)
			if ctx.Messages.At(0).Text() != "task" {
				t.Error("metadata history aliases the prompt callback")
			}
			order = append(order, "metadata")
			mutate(ctx.Agent)
			return "metadata", nil
		},
		BeforeModel: []sdk.BeforeModelCallback{func(ctx sdk.ModelRequestContext) error {
			checkAgent(ctx, ctx.Agent)
			order = append(order, "before")
			frozen = ctx.Request.Request()
			mutate(ctx.Agent)
			_, err := ctx.Request.TokenCount(ctx)
			return err
		}},
		OnEvent: []sdk.EventCallback{func(ctx sdk.EventContext) {
			checkAgent(ctx, ctx.Agent)
			if ctx.TaskID == "" || runID != "" && ctx.TaskID != runID {
				t.Error("incorrect event task identity")
			}
			mutate(ctx.Agent)
		}},
	}
	selectedModel := promptCountingModel{
		count: func(ctx context.Context, request model.Request) (model.TokenCount, error) {
			order = append(order, "count")
			if !reflect.DeepEqual(request, frozen) {
				t.Error("counter did not receive the frozen request")
			}
			return model.TokenCount{Known: true, Tokens: 10}, nil
		},
		generate: func(ctx context.Context, request model.Request) (model.Response, error) {
			order = append(order, "generate")
			if !reflect.DeepEqual(request, frozen) {
				t.Error("provider did not receive the counted request")
			}
			sections, err := promptSections(request.SystemPrompt())
			if err != nil || strings.TrimSpace(sections["system-prompt"]) != "guidance" || strings.TrimSpace(sections["system-metadata"]) != "metadata" {
				return model.Response{}, fmt.Errorf("composed request: %s, %v", request.SystemPrompt(), err)
			}
			if request.Tools().Len() != 1 || request.Messages().Len() != 2 || request.Messages().At(0).Text() != "task" || request.Messages().At(1).Text() != "[System notice]\ntemporary notice" {
				return model.Response{}, fmt.Errorf("incorrect frozen request: %+v", request)
			}
			return completion("done"), nil
		},
	}
	var ctx context.Context
	session, ctx = newPromptSession(t, dir, sdk.Agent{Name: "reviewer", Tools: []tool.Tool{tooltest.Fixture{Spec: spec("echo")}}, Callbacks: callbacks, Parameters: agentctx.AgentParameters{Model: selectedModel}})
	if err := session.EditContext(ctx, func(ctx sdk.ContextEditContext) error {
		checkAgent(ctx, ctx.Agent)
		mutate(ctx.Agent)
		_, err := ctx.Editor.IDs()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runSession(session, ctx, "task"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(order, []string{"prepare", "system", "metadata", "before", "count", "generate"}) {
		t.Fatalf("callback order: %v", order)
	}
	if session.History().Len() != 2 || session.Name() != "reviewer" || session.WorkingDir() != dir {
		t.Fatal("callback mutations or notices changed retained agent state")
	}
}
