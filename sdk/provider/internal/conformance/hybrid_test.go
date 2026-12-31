package conformance_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/provider/openrouter"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestHybridSearchReplayRestoreAndRevocation(t *testing.T) {
	for _, vendor := range []string{"openai", "anthropic", "google", "openrouter"} {
		t.Run(vendor, func(t *testing.T) {
			var sent []string
			transport := providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				var body json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				sent = append(sent, string(body))
				var name, callID string
				switch len(sent) {
				case 1:
					name, callID = model.ToolSearchName, "wire-search"
				case 2:
					name, callID = "lookup", "wire-lookup"
				case 4:
					name, callID = "lookup", "wire-restored"
				case 6:
					name, callID = "lookup", "wire-compacted"
				case 8:
					name, callID = model.ToolSearchName, "wire-revoked-search"
				case 9:
					name, callID = "lookup", "wire-revoked"
				}
				reply := hybridReply(vendor, name, callID)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(reply)), Request: r}, nil
			})
			selected := bindHybridFixture(t, vendor, &http.Client{Transport: transport})
			invocations := 0
			lookup := tooltest.Fixture{
				Spec: tool.Definition{Name: "lookup", Description: "Find a fixture record.", Parameters: map[string]any{
					"type": "object", "properties": map[string]any{"schema_fixture": map[string]any{"type": "string"}},
				}, OutputSchema: tool.TextSchema()},
				Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
					invocations++
					return tool.Text("fixture"), nil
				},
			}
			search := tooltest.Search("lookup")
			searches := 0
			search.Spec.Callbacks.AfterCall = []tool.AfterCallCallback{func(c tool.CallResultContext) {
				if c.Invoked && c.Err == nil {
					searches++
				}
			}}
			recipe := &sdk.Agent{
				Parameters:    agentctx.AgentParameters{Model: selected},
				Tools:         []tool.Tool{search},
				DeferredTools: []sdk.DeferredTool{{Tool: lookup}},
			}
			var saved sdk.AgentCheckpoint
			var messages []sdk.CheckpointMessage
			cfg := sdk.SessionConfig{WorkingDir: t.TempDir(), Checkpoint: func(event sdk.Checkpoint) error {
				snapshot, err := json.Marshal(event)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(snapshot, &event); err != nil {
					return err
				}
				if event.Agent != nil {
					saved = *event.Agent
				}
				if event.Context != nil {
					if event.Context.Replace {
						messages = nil
					}
					messages = append(messages, event.Context.Messages...)
				}
				return nil
			}}
			original, err := sdk.NewSession(t.Context(), recipe, cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = original.Close(context.Background()) })
			run := func(session *sdk.Session, task string) {
				t.Helper()
				if err := session.Start(task); err != nil {
					t.Fatal(err)
				}
				if _, err := session.Wait(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			run(original, "Find the fixture")
			if invocations != 1 || searches != 1 || len(sent) != 3 {
				t.Fatalf("initial exchange: %d searches, %d lookups, %d requests", searches, invocations, len(sent))
			}
			marker := map[string]string{"anthropic": `"type":"tool_reference"`, "google": `"type":"function_result"`}[vendor]
			if marker == "" {
				marker = `"type":"tool_search_output"`
			}
			if !strings.Contains(sent[0], search.Spec.Description) || strings.Contains(sent[0], `"name":"load_tools"`) ||
				!strings.Contains(sent[1], marker) || !strings.Contains(sent[1], "schema_fixture") || !strings.Contains(sent[1], "wire-search") {
				t.Fatalf("incorrect search exchange:\n%s\n%s", sent[0], sent[1])
			}
			if vendor == "openai" && !strings.Contains(sent[0], `"parallel_tool_calls":false`) {
				t.Fatalf("native search defaulted to parallel calls: %s", sent[0])
			}
			if hasCandidate := strings.Contains(sent[0], "schema_fixture"); hasCandidate != (vendor == "anthropic" || vendor == "openrouter") {
				t.Fatalf("unexpected initial catalog: %s", sent[0])
			}
			if err := original.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			saved.Messages = messages
			restored, err := sdk.RestoreSession(t.Context(), recipe, sdk.SessionConfig{WorkingDir: cfg.WorkingDir}, sdk.RestoreState{Agents: []sdk.AgentCheckpoint{saved}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = restored.Close(context.Background()) })
			run(restored, "Use the previously discovered tool")
			if invocations != 2 || !strings.Contains(sent[3], marker) || !strings.Contains(sent[3], "wire-lookup") ||
				bytes.Count([]byte(sent[3]), []byte("wire-search")) < 2 {
				t.Fatalf("restored search replay failed: %s", sent[3])
			}
			if err := restored.EditContext(t.Context(), func(c sdk.ContextEditContext) error {
				window, err := c.Editor.Window()
				if err != nil {
					return err
				}
				cursor, err := window.UnitCursor()
				if err != nil {
					return err
				}
				var exposures []sdk.ToolExposure
				for unit, ok := cursor.Prev(); ok; unit, ok = cursor.Prev() {
					exposures = append(exposures, unit.ToolExposures()...)
				}
				if len(exposures) != 1 || exposures[0].Definition.Name() != "lookup" {
					return fmt.Errorf("unexpected compacted exposures: %v", exposures)
				}
				return c.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{
					Messages:      []sdk.ContextMessage{{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "Compacted fixture context"})}},
					ToolExposures: exposures, ResetToolTimeline: true,
				}))
			}); err != nil {
				t.Fatal(err)
			}
			run(restored, "Use the tool after compaction")
			if invocations != 3 || !strings.Contains(sent[5], "schema_fixture") || strings.Contains(sent[5], "wire-search") ||
				strings.Contains(sent[5], `"defer_loading":true`) {
				t.Fatalf("compacted exposure lost: %s", sent[5])
			}
			op, err := restored.Update(t.Context(), sdk.AgentUpdate{Capabilities: capability.Update{Tools: map[string]bool{"lookup": false}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := op.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			run(restored, "Try the revoked tool")
			if invocations != 3 || strings.Contains(sent[7], "schema_fixture") || strings.Contains(sent[8], "schema_fixture") || !strings.Contains(sent[9], "not loaded") {
				t.Fatalf("revoked exposure survived: %s\n%s\n%s", sent[7], sent[8], sent[9])
			}
		})
	}
}

func bindHybridFixture(t *testing.T, vendor string, httpClient *http.Client) model.Model {
	t.Helper()
	connection := providertest.Connection(t, "test")
	const hybrid = model.ToolDiscoveryHybrid
	var selected model.Model
	var err error
	switch vendor {
	case "openai":
		selected, err = bindOpenAIModel(openai.ClientConfig{Connection: connection, HTTPClient: httpClient},
			openai.ModelConfig{Discovery: hybrid, Model: "gpt-6-luna"})
	case "anthropic":
		selected, err = bindAnthropicModel(anthropic.ClientConfig{Connection: connection, HTTPClient: httpClient},
			anthropic.ModelConfig{Discovery: hybrid, Model: "claude-sonnet-5-5"})
	case "google":
		selected, err = bindGoogleModel(google.ClientConfig{Connection: connection, HTTPClient: httpClient},
			google.ModelConfig{Discovery: hybrid, Model: "gemini-4-neon"})
	case "openrouter":
		selected, err = bindOpenRouterModel(openrouter.ClientConfig{Connection: connection, HTTPClient: httpClient},
			openrouter.ModelConfig{Discovery: hybrid, Model: "test/model"})
	}
	if err != nil {
		t.Fatal(err)
	}
	return selected
}

func hybridReply(vendor, name, id string) string {
	switch vendor {
	case "anthropic":
		if name != "" {
			return fmt.Sprintf(`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":%q,"name":%q,"input":{}}]}`, id, name)
		}
		return `{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}`
	case "google":
		if name != "" {
			return fmt.Sprintf(`{"status":"requires_action","steps":[{"type":"function_call","id":%q,"name":%q,"arguments":{}}]}`, id, name)
		}
		return `{"status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"done"}]}]}`
	default:
		if vendor == "openai" {
			if name == model.ToolSearchName {
				return fmt.Sprintf(`{"status":"completed","output":[{"type":"tool_search_call","execution":"client","status":"completed","call_id":%q,"arguments":{}}]}`, id)
			}
			if id == "wire-lookup" {
				return fmt.Sprintf(`{"status":"completed","output":[{"type":"function_call","call_id":%q,"name":%q,"namespace":%q,"arguments":"{}"}]}`, id, name, name)
			}
		}
		if name != "" {
			return fmt.Sprintf(`{"status":"completed","output":[{"type":"function_call","call_id":%q,"name":%q,"arguments":"{}"}]}`, id, name)
		}
		return `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`
	}
}

func TestInceptionPortableDiscovery(t *testing.T) {
	var sent []string
	httpClient := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		var body json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		sent = append(sent, string(body))
		reply := `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}]}`
		switch len(sent) {
		case 1:
			reply = `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"search","type":"function","function":{"name":"tool_search","arguments":"{}"}}]}}]}`
		case 2:
			reply = `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"load","type":"function","function":{"name":"load_tools","arguments":"{\"names\":[\"lookup\"]}"}}]}}]}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(reply)), Request: r}, nil
	})}
	client, err := inception.NewClient(inception.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: httpClient})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SelectModel(inception.ModelConfig{Model: "mercury-3", Discovery: model.ToolDiscoveryHybrid}); err == nil {
		t.Fatal("Inception accepted explicit hybrid mode")
	}
	selected, err := client.SelectModel(inception.ModelConfig{Model: "mercury-3", Discovery: model.ToolDiscoveryClient})
	if err != nil {
		t.Fatal(err)
	}
	lookup := tooltest.Fixture{Spec: tool.Definition{Name: "lookup", Description: "portable schema fixture",
		Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}}
	session, err := sdk.NewSession(t.Context(), &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: selected},
		Tools:      []tool.Tool{tooltest.Search("lookup")}, DeferredTools: []sdk.DeferredTool{{Tool: lookup}},
	}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	if err := session.Start("Search and load a tool"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 3 || strings.Contains(sent[0], "portable schema fixture") || strings.Contains(sent[1], "portable schema fixture") ||
		!strings.Contains(sent[2], "portable schema fixture") || strings.Contains(sent[2], "tool_search_output") {
		t.Fatalf("unexpected portable loading exchange: %v", sent)
	}
}
