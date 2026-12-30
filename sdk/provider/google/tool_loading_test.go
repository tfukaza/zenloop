package google_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
)

func retrievalModel(t *testing.T, mode string, httpClient *http.Client) model.Model {
	t.Helper()
	discovery := model.ToolDiscoveryZenLoop
	if mode == "server" {
		discovery = model.ToolDiscoveryProvider
	}
	m, err := bindGoogleModel(google.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: httpClient},
		google.ModelConfig{Model: "gemini-4-neon", Discovery: discovery, Options: google.Options{NativeToolLoading: mode == "client"}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestGeminiClientRetrievalReturnsTypedSchemas(t *testing.T) {
	var requests []providertest.ToolRequest
	httpClient := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		var body providertest.ToolRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		requests = append(requests, body)
		reply := `{"status":"completed","steps":[]}`
		if len(requests) == 1 {
			reply = `{"status":"requires_action","steps":[{"type":"function_call","id":"wire_search","name":"search_tools","arguments":{"query":"lookup"},"signature":"opaque"}]}`
		}
		return providertest.JSONResponse(r, http.StatusOK, reply), nil
	})}
	m := retrievalModel(t, "client", httpClient)
	if caps := model.ToolLoadingCapabilitiesOf(m); !caps.ClientSearch || model.HostedDeferredSearch(m) {
		t.Fatalf("client capability = %+v", caps)
	}
	user := model.NewMessage(model.MessageInput{Role: model.User, Text: "Find the case"})
	req := model.RequestInput{Messages: []model.Message{user}, Tools: []model.ToolDefinition{providertest.LookupTool("search_tools", false)}}
	out, err := m.Generate(t.Context(), model.NewRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	if tools := requests[0].Tools; len(tools) != 1 || tools[0]["type"] != "tool_search" || tools[0]["execution"] != "client" {
		t.Fatalf("wrong client selector %v", tools)
	}
	result := model.NewToolResult(model.ToolResultInput{CallID: "wire_search", Name: "search_tools", SchemaTools: []model.ToolDefinition{providertest.LookupTool("lookup", false)}})
	req.Messages = append(req.Messages, out.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{result}}))
	if _, err := m.Generate(t.Context(), model.NewRequest(req)); err != nil {
		t.Fatal(err)
	}
	input := requests[1].Input
	if len(input) != 3 || !strings.Contains(string(input[1]), `"signature":"opaque"`) ||
		!strings.Contains(string(input[2]), `"result":[{"type":"function","name":"lookup"`) {
		t.Fatalf("search exchange was not replayed as native schemas: %s", input)
	}
	reset := m.(model.ContextResetter)
	for _, slice := range [][]model.Message{req.Messages, req.Messages[2:]} {
		if _, err := reset.ResetContext(t.Context(), slice); !errors.Is(err, model.ErrToolExposureResetUnsafe) {
			t.Fatalf("reset = %v", err)
		}
	}
}

func TestGeminiToolReplacementRestartsCompletedPrefix(t *testing.T) {
	for _, mode := range []string{"client", "server"} {
		t.Run(mode, func(t *testing.T) {
			var sent []providertest.ToolRequest
			client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				var body providertest.ToolRequest
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				sent = append(sent, body)
				return providertest.JSONResponse(r, http.StatusOK, `{"status":"completed","steps":[]}`), nil
			})}
			m := retrievalModel(t, mode, client)
			first := providertest.LookupTool("lookup", true)
			updated := providertest.RequireRegion(first)
			name, defs := "lookup", []model.ToolDefinition(nil)
			if mode == "client" {
				name, defs = "search_tools", []model.ToolDefinition{first.WithDeferred(false)}
			}
			exchange := func(id, toolName, signature string, schemas []model.ToolDefinition) []model.Message {
				raw := `{"type":"function_call","id":"` + id + `","name":"` + toolName + `","arguments":{},"signature":"` + signature + `"}`
				return []model.Message{
					model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{
						model.NewToolCall(model.ToolCallInput{ID: id, Name: toolName, Arguments: json.RawMessage("{}")}),
					}, Replay: model.NewReplay("google", "gemini-4-neon", "https://generativelanguage.googleapis.com",
						[]model.JSON{model.NewJSON([]byte(raw))})}),
					model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{
						model.NewToolResult(model.ToolResultInput{CallID: id, Name: toolName, Data: json.RawMessage(`{"found":true}`), SchemaTools: schemas}),
					}}),
				}
			}
			old := exchange("old", name, "old-signature", defs)
			if mode == "server" {
				wire := old[0].Replay()
				blocks := []model.JSON{
					model.NewJSON([]byte(`{"type":"tool_search_call","id":"old-search","signature":"signed-search"}`)),
					model.NewJSON([]byte(`{"type":"tool_search_result","call_id":"old-search","signature":"signed-result","result":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}`)),
					wire.Blocks().At(0),
				}
				old[0] = old[0].WithReplay(model.NewReplay(wire.Provider(), wire.Model(), wire.Endpoint(), blocks))
			}
			original := old[0].Replay()
			user := model.NewMessage(model.MessageInput{Role: model.User, Text: "Look up the newer record"})
			search := providertest.LookupTool("search_tools", false)
			input := model.RequestInput{
				Messages: append(old, user), Tools: []model.ToolDefinition{first, search},
				ActiveTools:   []model.ToolDefinition{updated, search},
				ToolUpdates:   []model.ToolUpdate{{BeforeMessage: 3, Added: model.NewList([]model.ToolDefinition{updated})}},
				ToolExposures: []model.ToolExposure{{BeforeMessage: 2, Definition: first}},
			}
			prepared, err := model.PrepareRequest(t.Context(), m, model.NewRequest(input), false)
			if err != nil {
				t.Fatal(err)
			}
			restarted, carried := prepared.ToolPrefixRestart()
			if !restarted || carried.Len() != 1 || carried.At(0) != updated || !old[0].Replay().Equal(original) {
				t.Fatal("request did not carry the current schema while preserving stored replay")
			}
			if _, err := m.Generate(t.Context(), prepared.Request()); err != nil {
				t.Fatal(err)
			}
			if data, _ := json.Marshal(sent[0].Input); strings.Contains(string(data), "old-signature") || strings.Contains(string(data), "signed-result") ||
				!strings.Contains(string(data), "Historical tool result") || !strings.Contains(string(data), "found") {
				t.Fatalf("stale native schema or missing historical content: %s", data)
			}
			if mode == "server" {
				sent[0].Tools = sent[0].Tools[1:]
			}
			wire := sent[0].Tools[0]
			schema, _ := json.Marshal(wire["parameters"])
			if wire["name"] != "lookup" || wire["defer_loading"] == true || !strings.Contains(string(schema), `"required":["region"]`) {
				t.Fatalf("updated exposed tool is not callable: %+v", wire)
			}
			tail := exchange("new", "lookup", "new-signature", nil)
			input.Messages = append(input.Messages, tail...)
			input.ToolReplayStart, input.Tools, input.ToolUpdates = 3, input.ActiveTools, nil
			input.ToolExposures = []model.ToolExposure{{BeforeMessage: 3, Definition: updated, Baseline: true}}
			replay, err := model.PrepareRequest(t.Context(), m, model.NewRequest(input), false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Generate(t.Context(), replay.Request()); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(sent[0].Input, sent[1].Input[:3]) || !strings.Contains(string(sent[1].Input[3]), `"signature":"new-signature"`) {
				t.Fatalf("fresh prefix or signed tail changed: %s", sent[1].Input)
			}
			input.Messages = old[:1]
			input.ToolReplayStart = 0
			input.Tools = []model.ToolDefinition{first.WithDeferred(false), search}
			input.ActiveTools = []model.ToolDefinition{search}
			input.ToolUpdates = []model.ToolUpdate{{BeforeMessage: 1, Removed: model.NewList([]string{"lookup"})}}
			if _, err := model.PrepareRequest(t.Context(), m, model.NewRequest(input), false); !errors.Is(err, model.ErrToolExposureResetUnsafe) {
				t.Fatalf("unfinished exchange reset = %v", err)
			}
		})
	}
}

func TestGeminiPrefixRestartKeepsToolResultImage(t *testing.T) {
	screenshot, encoded := providertest.PNG(t)
	single := []model.ContentPart{{Text: "captured"}, {Image: screenshot}}
	double := []model.ContentPart{{Text: "captured"}, {Image: screenshot}, {Text: "after"}, {Image: screenshot}}
	for _, tc := range []struct {
		name       string
		images     bool
		content    []model.ContentPart
		failure    *model.ToolError
		wantImages int
	}{
		{name: "images enabled", images: true, content: single, wantImages: 1},
		{name: "images disabled", content: single, wantImages: 1},
		{name: "failed result with two images", images: true, content: double, failure: &model.ToolError{Message: "partial-error"}, wantImages: 2},
		{name: "failed result with two images disabled", content: double, failure: &model.ToolError{Message: "partial-error"}, wantImages: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent [][]byte
			client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				sent = append(sent, body)
				return providertest.JSONResponse(r, http.StatusOK, `{"status":"completed","steps":[]}`), nil
			})}
			m := retrievalModel(t, "server", client)
			first := providertest.LookupTool("lookup", true)
			updated := providertest.RequireRegion(first)
			nativeCall := func(id, signature string) model.Message {
				return model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{
					model.NewToolCall(model.ToolCallInput{ID: id, Name: "lookup", Arguments: json.RawMessage("{}")}),
				}, Replay: model.NewReplay("google", "gemini-4-neon", "https://generativelanguage.googleapis.com", []model.JSON{
					model.NewJSON([]byte(`{"type":"function_call","id":"` + id + `","name":"lookup","arguments":{},"signature":"` + signature + `"}`)),
				})})
			}
			result := model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{
				model.NewToolResult(model.ToolResultInput{CallID: "old", Name: "lookup", Content: tc.content, Error: tc.failure}),
			}})
			user := model.NewMessage(model.MessageInput{Role: model.User, Text: "Look up the newer record"})
			input := model.RequestInput{
				Messages: []model.Message{nativeCall("old", "old-signature"), result, user}, Tools: []model.ToolDefinition{first},
				ActiveTools:   []model.ToolDefinition{updated},
				ToolUpdates:   []model.ToolUpdate{{BeforeMessage: 3, Added: model.NewList([]model.ToolDefinition{updated})}},
				ToolExposures: []model.ToolExposure{{BeforeMessage: 2, Definition: first}},
			}
			prepared, err := model.PrepareRequest(t.Context(), m, model.NewRequest(input), tc.images)
			if err != nil {
				t.Fatal(err)
			}
			if restarted, _ := prepared.ToolPrefixRestart(); !restarted {
				t.Fatal("changed exposed schema did not restart the prefix")
			}
			if _, err := m.Generate(t.Context(), prepared.Request()); err != nil {
				t.Fatalf("restarted prefix with a tool result image: %v", err)
			}
			if len(sent) != 1 {
				t.Fatalf("requests = %d", len(sent))
			}
			if strings.Contains(string(sent[0]), "old-signature") {
				t.Fatalf("stale native replay was sent: %s", sent[0])
			}
			type step struct {
				Type    string
				Content []struct {
					Type, Text, Data string
					MIMEType         string `json:"mime_type"`
				}
			}
			var wire struct{ Input []step }
			if err := json.Unmarshal(sent[0], &wire); err != nil {
				t.Fatal(err)
			}
			resultStep, notices, imageSteps := -1, 0, []int(nil)
			for i, step := range wire.Input {
				for _, part := range step.Content {
					notices += strings.Count(part.Text, "omitted from text")
					if strings.Contains(part.Text, "Historical tool result for lookup: captured") {
						if resultStep != -1 || step.Type != "model_output" || tc.failure != nil && !strings.Contains(part.Text, tc.failure.Message) {
							t.Fatalf("historical result is not one complete model_output step: %s", sent[0])
						}
						resultStep = i
					}
					if part.Type != "image" {
						continue
					}
					if step.Type != "user_input" || part.MIMEType != "image/png" || part.Data != encoded {
						t.Fatalf("historical image left its user_input step or changed: %s", sent[0])
					}
					imageSteps = append(imageSteps, i)
				}
			}
			if resultStep == -1 {
				t.Fatalf("historical result missing: %s", sent[0])
			}
			if tc.images {
				if notices > tc.wantImages || strings.Count(string(sent[0]), encoded) != tc.wantImages ||
					!slices.Equal(imageSteps, slices.Repeat([]int{resultStep + 1}, tc.wantImages)) {
					t.Fatalf("%d notices, images in steps %v; want %d images in the step after %d: %s", notices, imageSteps, tc.wantImages, resultStep, sent[0])
				}
			} else if notices != tc.wantImages || strings.Contains(string(sent[0]), encoded) {
				t.Fatalf("%d omission notices, want %d and no image: %s", notices, tc.wantImages, sent[0])
			}

			tail := model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{
				model.NewToolResult(model.ToolResultInput{CallID: "new", Name: "lookup", Data: json.RawMessage(`{"found":true}`)}),
			}})
			input.Messages = append(input.Messages, nativeCall("new", "new-signature"), tail)
			input.ToolReplayStart, input.Tools, input.ToolUpdates = 3, input.ActiveTools, nil
			input.ToolExposures = []model.ToolExposure{{BeforeMessage: 3, Definition: updated, Baseline: true}}
			replay, err := model.PrepareRequest(t.Context(), m, model.NewRequest(input), tc.images)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Generate(t.Context(), replay.Request()); err != nil {
				t.Fatalf("replay of the restarted prefix: %v", err)
			}
			var before, after struct{ Input []json.RawMessage }
			if err := json.Unmarshal(sent[0], &before); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(sent[1], &after); err != nil {
				t.Fatal(err)
			}
			if len(after.Input) <= len(before.Input) || !slices.EqualFunc(before.Input, after.Input[:len(before.Input)], func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
				t.Fatalf("rebuilt prefix changed on replay: %s", sent[1])
			}
			if !tc.images {
				return
			}
			input.Messages = append(input.Messages, model.NewMessage(model.MessageInput{Role: model.Assistant, Content: []model.ContentPart{{Image: screenshot}}}))
			for _, replayStart := range []int{3, len(input.Messages)} {
				input.ToolReplayStart = replayStart
				invalid, err := model.PrepareRequest(t.Context(), m, model.NewRequest(input), true)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := m.Generate(t.Context(), invalid.Request()); err == nil || !strings.Contains(err.Error(), `unsupported for role "assistant"`) || len(sent) != 2 {
					t.Fatalf("assistant image accepted with replay start %d: %v, requests = %d", replayStart, err, len(sent))
				}
			}
		})
	}
}

func TestGeminiNeverSendsAssistantToolResultImages(t *testing.T) {
	screenshot, encoded := providertest.PNG(t)
	user := model.NewMessage(model.MessageInput{Role: model.User, Text: "Capture the screen"})
	stray := model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "noted", ToolResults: []model.ToolResult{
		model.NewToolResult(model.ToolResultInput{CallID: "stray", Name: "capture", Content: []model.ContentPart{{Image: screenshot}}}),
	}})
	first := providertest.LookupTool("lookup", true)
	updated := providertest.RequireRegion(first)
	for _, tc := range []struct {
		name      string
		retrieval bool
		restart   bool
		input     model.RequestInput
	}{
		{name: "ordinary model", input: model.RequestInput{Messages: []model.Message{user, stray}, ToolReplayStart: 2}},
		{name: "rebuilt prefix", retrieval: true, restart: true, input: model.RequestInput{
			Messages: []model.Message{user, stray}, Tools: []model.ToolDefinition{first}, ActiveTools: []model.ToolDefinition{updated},
			ToolUpdates:   []model.ToolUpdate{{BeforeMessage: 2, Added: model.NewList([]model.ToolDefinition{updated})}},
			ToolExposures: []model.ToolExposure{{BeforeMessage: 1, Definition: first}},
		}},
		{name: "after the replay start", retrieval: true, input: model.RequestInput{
			Messages: []model.Message{user, stray}, Tools: []model.ToolDefinition{updated}, ToolReplayStart: 1,
			ToolExposures: []model.ToolExposure{{BeforeMessage: 1, Definition: updated, Baseline: true}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent [][]byte
			client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				sent = append(sent, body)
				return providertest.JSONResponse(r, http.StatusOK, `{"status":"completed","steps":[]}`), nil
			})}
			var m model.Model
			if tc.retrieval {
				m = retrievalModel(t, "server", client)
			} else {
				bound, err := bindGoogleModel(google.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: client}, google.ModelConfig{Model: "gemini-2.5-flash"})
				if err != nil {
					t.Fatal(err)
				}
				m = bound
			}
			prepared, err := model.PrepareRequest(t.Context(), m, model.NewRequest(tc.input), true)
			if err != nil {
				t.Fatal(err)
			}
			if restarted, _ := prepared.ToolPrefixRestart(); restarted != tc.restart {
				t.Fatalf("restarted = %v", restarted)
			}
			if _, err := m.Generate(t.Context(), prepared.Request()); err != nil {
				t.Fatal(err)
			}
			if len(sent) != 1 || strings.Contains(string(sent[0]), encoded) || !strings.Contains(string(sent[0]), "noted") {
				t.Fatalf("assistant tool result image was sent or its text lost: %s", sent)
			}
		})
	}
}
