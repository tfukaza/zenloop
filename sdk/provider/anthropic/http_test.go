package anthropic_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
)

func TestNativeArgumentsRemainIndependentOfPublicProjection(t *testing.T) {
	const native = `[{"type":"thinking","thinking":"","signature":"opaque","future":{"integer":9007199254740993}},{"type":"redacted_thinking","data":"secret"},{"type":"tool_use","id":"call","name":"echo","input":{"integer":9007199254740993,"decimal":1.2300e+09},"future":true}]`
	requests := 0
	m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: providertest.Connection(t, "test"), BaseURL: "https://test.invalid/prefix/", HTTPClient: &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		requests++
		if r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("Anthropic-Version") != "2026-10-21" {
			return nil, fmt.Errorf("authentication or API version missing")
		}
		var body struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			MaxTokens   *int     `json:"max_tokens"`
			Temperature *float64 `json:"temperature"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if requests > 1 {
			if len(body.Messages) != 3 || !bytes.Equal(body.Messages[1].Content, []byte(native)) {
				return nil, fmt.Errorf("native replay changed: %s", body.Messages[1].Content)
			}
		}
		if requests == 3 {
			if r.URL.Path != "/prefix/v1/messages/count_tokens" || body.MaxTokens != nil || body.Temperature != nil {
				return nil, fmt.Errorf("counting endpoint/options changed")
			}
			return providertest.JSONResponse(r, http.StatusOK, `{"input_tokens":42}`), nil
		}
		if r.URL.Path != "/prefix/v1/messages" || body.MaxTokens == nil || *body.MaxTokens != 4096 || body.Temperature == nil || *body.Temperature != 0 {
			return nil, fmt.Errorf("generation fields changed")
		}
		return providertest.JSONResponse(r, http.StatusOK, `{"id":"reported","model":"reported-model","stop_reason":"tool_use","content":`+native+`,"usage":{"input_tokens":3,"output_tokens":2}}`), nil
	})}}, anthropic.ModelConfig{Model: "configured", Options: anthropic.Options{Temperature: new(float64)}})
	if err != nil {
		t.Fatal(err)
	}
	req := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}})
	out, err := m.Generate(context.Background(), req)
	if err != nil || out.Message.ToolCalls().Len() != 1 {
		t.Fatalf("first: %+v %v", out, err)
	}
	if out.Message.ToolCalls().At(0).Arguments().String() != `{"integer":9007199254740993,"decimal":1.2300e+09}` {
		t.Fatal("argument precision changed")
	}
	out.Message.ToolCalls().At(0).Input().Arguments[0] = '['
	{
		input := req.Input()
		input.Messages = append(input.Messages, out.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: json.RawMessage("{\"text\":\"result\"}")})}}))
		req = model.NewRequest(input)
	}
	if _, err = m.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	count, err := m.CountInputTokens(context.Background(), req)
	if err != nil || count.Tokens != 42 || requests != 3 {
		t.Fatalf("count: %+v %v requests=%d", count, err, requests)
	}
}

func TestManualThinkingBudgetMustFitOutputLimit(t *testing.T) {
	budget := int64(8192)
	options := anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "enabled", BudgetTokens: &budget}}
	bind := func() error {
		_, err := bindAnthropicModel(anthropic.ClientConfig{Connection: providertest.Connection(t, "test")}, anthropic.ModelConfig{Model: "configured", MaxOutputTokens: 4096, Options: options})
		return err
	}
	if err := bind(); err == nil {
		t.Fatal("oversized manual budget accepted")
	}
	options.Betas = []string{"interleaved-thinking-2025-05-14"}
	if err := bind(); err != nil {
		t.Fatal(err)
	}
}

func TestOptionalUsageAndDiagnosticValues(t *testing.T) {
	for _, tc := range []struct {
		name, usage  string
		known        bool
		input, total int64
		read, write  *int64
	}{
		{name: "missing", usage: `{}`},
		{name: "explicit zero", usage: `{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`, known: true, read: new(int64), write: new(int64)},
		{name: "cache normalized", usage: `{"input_tokens":3,"output_tokens":2,"cache_read_input_tokens":7,"cache_creation_input_tokens":11}`, known: true, input: 21, total: 23, read: new(int64(7)), write: new(int64(11))},
		{name: "null details", usage: `{"input_tokens":3,"output_tokens":2,"cache_read_input_tokens":null,"cache_creation_input_tokens":null}`, known: true, input: 3, total: 5},
		{name: "invalid details stay absent", usage: `{"input_tokens":3,"cache_read_input_tokens":"7","cache_creation_input_tokens":1.0}`, input: 3, total: 3},
		{name: "invalid input stays unknown", usage: `{"input_tokens":true,"output_tokens":2}`, total: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				_, err := io.Copy(io.Discard, r.Body)
				if err != nil {
					return nil, err
				}
				return providertest.JSONResponse(r, http.StatusOK, `{"id":123,"model":true,"service_tier":false,"input_transformations":null,"stop_reason":"end_turn","content":[],"usage":`+tc.usage+`}`), nil
			})}}, anthropic.ModelConfig{Model: "configured"})
			if err != nil {
				t.Fatal(err)
			}
			out, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}}))
			if err != nil {
				t.Fatal(err)
			}
			if (out.InputTokenCount != nil) != tc.known || out.Usage.InputTokens != tc.input || out.Usage.TotalTokens != tc.total || !reflect.DeepEqual(out.Usage.CachedInputTokens, tc.read) || !reflect.DeepEqual(out.Usage.CacheWriteTokens, tc.write) {
				t.Fatalf("usage: %+v count=%+v", out.Usage, out.InputTokenCount)
			}
			if out.Metadata.ResponseID != "" || out.Metadata.Model != "" || out.Metadata.ServiceTier != "" || string(out.Metadata.InputTransformations) != "null" {
				t.Fatalf("metadata: %+v", out.Metadata)
			}
		})
	}
}

func TestResponseDiagnosticFields(t *testing.T) {
	const transformations = `[{"type":"thinking_dropped","reason":"prefix_binding_mismatch"}]`
	m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return nil, err
		}
		return providertest.JSONResponse(r, http.StatusOK, `{"id":"response","model":"model","service_tier":"priority","stop_reason":"end_turn","status":"completed","reasoning":{"context":"all_turns"},"prompt_cache_diagnostics":{"cache":"other"},"input_transformations":`+transformations+`,"content":[{"type":"thinking","thinking":"","signature":"secret"}]}`), nil
	})}}, anthropic.ModelConfig{Model: "configured"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := m.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}}))
	if err != nil {
		t.Fatal(err)
	}
	want := model.Metadata{ResponseID: "response", Model: "model", ServiceTier: "priority", StopReason: "end_turn", InputTransformations: json.RawMessage(transformations)}
	if !reflect.DeepEqual(out.Metadata, want) {
		t.Fatalf("metadata: got %+v; want %+v", out.Metadata, want)
	}
}

func bindAnthropicModel(connection anthropic.ClientConfig, config anthropic.ModelConfig) (*anthropic.Model, error) {
	client, err := anthropic.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*anthropic.Model), nil
}

func TestRuntimeContextPlacementAndCacheBoundary(t *testing.T) {
	user := model.NewMessage(model.MessageInput{Role: model.User, Text: "[Runtime context]\nliteral user text"})
	initial := model.NewMessage(model.MessageInput{Role: model.Developer, Text: "[Runtime context]\ninitial catalog"})
	call := model.NewToolCall(model.ToolCallInput{ID: "call", Name: "echo", Arguments: json.RawMessage(`{}`)})
	assistant := model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call}})
	result := model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: call.ID(), Name: call.Name(), Data: json.RawMessage(`{}`)})}})
	change := model.NewMessage(model.MessageInput{Role: model.Developer, Text: "[Runtime context]\nnew catalog"})
	notice := model.NewMessage(model.MessageInput{Role: model.Developer, Text: "[System notice]\nworking"})
	for _, tc := range []struct {
		name, id, endpoint, contextRole string
	}{
		{"supported snapshot", "claude-opus-5-5-20261120", "", "system"},
		{"unsupported model", "claude-sonnet-5", "", "user"},
		{"alternate endpoint", "claude-opus-5-5", "https://alternate.invalid", "user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type message struct {
				Role    string
				Content []map[string]any
			}
			var requests [][]message
			transport := providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				var body struct{ Messages []message }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				requests = append(requests, body.Messages)
				if strings.HasSuffix(r.URL.Path, "count_tokens") {
					return providertest.JSONResponse(r, http.StatusOK, `{"input_tokens":42}`), nil
				}
				return providertest.JSONResponse(r, http.StatusOK, `{"stop_reason":"end_turn","content":[]}`), nil
			})
			m, err := bindAnthropicModel(anthropic.ClientConfig{BaseURL: tc.endpoint, Connection: providertest.Connection(t, "test"), HTTPClient: &http.Client{Transport: transport}}, anthropic.ModelConfig{Model: tc.id})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{user, initial}})); err != nil {
				t.Fatal(err)
			}
			req := model.NewRequest(model.RequestInput{Messages: []model.Message{user, initial, assistant, result, change}, RequestOnlyMessages: []model.Message{notice}})
			if _, err := m.Generate(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			if _, err := m.CountInputTokens(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			if len(requests) != 3 || len(requests[1]) != 6 || !reflect.DeepEqual(requests[0], requests[1][:2]) {
				t.Fatalf("provider prefix changed: %+v", requests)
			}
			generation, counting := requests[1], requests[2]
			for i, role := range []string{"user", tc.contextRole, "assistant", "user", tc.contextRole, tc.contextRole} {
				if generation[i].Role != role {
					t.Fatalf("message %d = %+v, expected role %q", i, generation[i], role)
				}
			}
			tools := generation[2].Content[0]
			results := generation[3].Content[0]
			if tools["type"] != "tool_use" || results["type"] != "tool_result" || tools["id"] != results["tool_use_id"] {
				t.Fatalf("tool exchange changed: %+v %+v", tools, results)
			}
			if generation[4].Content[0]["cache_control"] == nil || generation[5].Content[0]["cache_control"] != nil {
				t.Fatal("cache included the temporary live notice")
			}
			delete(generation[4].Content[0], "cache_control")
			if !reflect.DeepEqual(generation, counting) {
				t.Fatalf("count and generation inputs differ: %+v versus %+v", generation, counting)
			}
		})
	}
}

func TestRuntimeContextWithoutLegalSystemAnchor(t *testing.T) {
	update := model.NewMessage(model.MessageInput{Role: model.Developer, Text: "[Runtime context]\nroute changed"})
	user := model.NewMessage(model.MessageInput{Role: model.User, Text: "work"})
	assistant := model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "previous response"})
	var roles []string
	m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var body struct{ Messages []struct{ Role string } }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		for _, message := range body.Messages {
			roles = append(roles, message.Role)
		}
		return providertest.JSONResponse(r, http.StatusOK, `{"stop_reason":"end_turn","content":[]}`), nil
	})}}, anthropic.ModelConfig{Model: "claude-opus-5-5"})
	if err != nil {
		t.Fatal(err)
	}
	request := model.NewRequest(model.RequestInput{Messages: []model.Message{update, user, update, user, assistant, update}})
	if _, err := m.Generate(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if expected := []string{"user", "user", "user", "user", "assistant", "user"}; !reflect.DeepEqual(roles, expected) {
		t.Fatalf("illegal system message placement: got %v, want %v", roles, expected)
	}
}

func TestPromptCacheOptionsOnWire(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options anthropic.Options
		want    string
	}{
		{name: "default", want: `{"type":"ephemeral"}`},
		{name: "one hour", options: anthropic.Options{CacheControl: &anthropic.CacheOptions{Type: "ephemeral", TTL: "1h"}}, want: `{"type":"ephemeral","ttl":"1h"}`},
		{name: "TTL only", options: anthropic.Options{CacheControl: &anthropic.CacheOptions{TTL: "5m"}}, want: `{"type":"ephemeral","ttl":"5m"}`},
		{name: "extension", options: anthropic.Options{ExtraBody: map[string]json.RawMessage{"cache_control": json.RawMessage(`{"type":"ephemeral","ttl":"1h"}`)}}, want: `{"type":"ephemeral","ttl":"1h"}`},
		{name: "disabled", options: anthropic.Options{DisablePromptCaching: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				calls++
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				if strings.HasSuffix(r.URL.Path, "count_tokens") {
					if cacheMarkerCount(body) != 0 {
						return nil, fmt.Errorf("count request contains cache annotations: %s", body)
					}
					return providertest.JSONResponse(r, http.StatusOK, `{"input_tokens":42}`), nil
				}
				if !sameJSON(body["cache_control"], json.RawMessage(tc.want)) {
					return nil, fmt.Errorf("cache_control=%s, want %s", body["cache_control"], tc.want)
				}
				return providertest.JSONResponse(r, http.StatusOK, `{"stop_reason":"end_turn","content":[]}`), nil
			})}}, anthropic.ModelConfig{Model: "configured", Options: tc.options})
			if err != nil {
				t.Fatal(err)
			}
			// Options are snapshotted, including both typed pointers and extension bytes.
			if tc.options.CacheControl != nil {
				tc.options.CacheControl.TTL = "invalid"
			}
			if b := tc.options.ExtraBody["cache_control"]; len(b) > 0 {
				b[0] = '['
			}
			req := model.NewRequest(model.RequestInput{SystemPrompt: "stable system", Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}})
			if _, err = m.Generate(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if _, err = m.CountInputTokens(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if calls != 2 {
				t.Fatalf("calls=%d", calls)
			}
		})
	}
}

func TestPromptCacheOptionErrors(t *testing.T) {
	for _, options := range []anthropic.Options{
		{DisablePromptCaching: true, CacheControl: &anthropic.CacheOptions{Type: "ephemeral"}},
		{DisablePromptCaching: true, ExtraBody: map[string]json.RawMessage{"cache_control": json.RawMessage(`{"type":"ephemeral"}`)}},
		{CacheControl: &anthropic.CacheOptions{Type: "other"}},
		{CacheControl: &anthropic.CacheOptions{TTL: "2h"}},
		{ExtraBody: map[string]json.RawMessage{"cache_control": json.RawMessage(`null`)}},
		{ExtraBody: map[string]json.RawMessage{"cache_control": json.RawMessage(`false`)}},
	} {
		if _, err := bindAnthropicModel(anthropic.ClientConfig{Connection: providertest.Connection(t, "test")}, anthropic.ModelConfig{Model: "configured", Options: options}); err == nil {
			t.Fatalf("invalid cache options accepted: %+v", options)
		}
	}
}

func TestRequestOnlyNoticeCacheBoundary(t *testing.T) {
	tool := providertest.ToolDefinition(model.ToolDefinitionInput{Name: "echo", Description: "Echo", Parameters: map[string]any{"type": "object"}})
	user := model.NewMessage(model.MessageInput{Role: model.User, Text: "retained"})
	call := model.NewToolCall(model.ToolCallInput{ID: "call", Name: "echo", Arguments: json.RawMessage(`{}`)})
	assistant := model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call}})
	result := model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: json.RawMessage(`{"ok":true}`)})}})
	for _, tc := range []struct {
		name     string
		input    model.RequestInput
		want     string
		wantText string
		disabled bool
	}{
		{name: "retained user", input: model.RequestInput{Messages: []model.Message{user}}, want: "text", wantText: "retained"},
		{name: "retained tool result", input: model.RequestInput{Messages: []model.Message{assistant, result}}, want: "tool_result"},
		{name: "retained tool use", input: model.RequestInput{Messages: []model.Message{assistant}, RequestOnlyMessages: []model.Message{result}}, want: "tool_use"},
		{name: "skipped empty assistant", input: model.RequestInput{Messages: []model.Message{user, model.NewMessage(model.MessageInput{Role: model.Assistant})}}, want: "text", wantText: "retained"},
		{name: "system fallback", input: model.RequestInput{SystemPrompt: "system"}, want: "text", wantText: "system"},
		{name: "tool fallback", input: model.RequestInput{Tools: []model.ToolDefinition{tool}}, want: "echo"},
		{name: "empty retained text falls back", input: model.RequestInput{SystemPrompt: "system", Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User})}}, want: "text", wantText: "system"},
		{name: "no eligible prefix", input: model.RequestInput{}},
		{name: "disabled", input: model.RequestInput{Messages: []model.Message{user}}, disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.input.RequestOnlyMessages = append(tc.input.RequestOnlyMessages, model.NewMessage(model.MessageInput{Role: model.User, Text: "temporary notice"}))
			calls := 0
			options := anthropic.Options{DisablePromptCaching: tc.disabled}
			if !tc.disabled {
				options.CacheControl = &anthropic.CacheOptions{TTL: "1h"}
			}
			m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				calls++
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				if strings.HasSuffix(r.URL.Path, "count_tokens") {
					if cacheMarkerCount(body) != 0 {
						return nil, fmt.Errorf("cache annotations in count request")
					}
					return providertest.JSONResponse(r, http.StatusOK, `{"input_tokens":42}`), nil
				}
				if body["cache_control"] != nil {
					return nil, fmt.Errorf("automatic caching includes temporary suffix")
				}
				marked := cacheMarkedObjects(body)
				wantCount := 0
				if tc.want != "" {
					wantCount = 1
				}
				if len(marked) != wantCount {
					return nil, fmt.Errorf("marked blocks=%s, want %d", marked, wantCount)
				}
				if len(marked) > 0 {
					b := marked[0]
					if tc.wantText != "" && string(b["text"]) != fmt.Sprintf("%q", tc.wantText) {
						return nil, fmt.Errorf("wrong cached text: %s, want %q", b["text"], tc.wantText)
					}
					if string(b["type"]) != fmt.Sprintf("%q", tc.want) && string(b["name"]) != fmt.Sprintf("%q", tc.want) {
						return nil, fmt.Errorf("wrong cache block: %s", b)
					}
					if !sameJSON(b["cache_control"], json.RawMessage(`{"type":"ephemeral","ttl":"1h"}`)) {
						return nil, fmt.Errorf("TTL lost: %s", b)
					}
				}
				return providertest.JSONResponse(r, http.StatusOK, `{"stop_reason":"end_turn","content":[]}`), nil
			})}}, anthropic.ModelConfig{Model: "configured", Options: options})
			if err != nil {
				t.Fatal(err)
			}
			req := model.NewRequest(tc.input)
			if _, err = m.Generate(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if _, err = m.CountInputTokens(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if calls != 2 {
				t.Fatalf("calls=%d", calls)
			}
		})
	}
}

func TestNoticeCachingPreservesNativeReplay(t *testing.T) {
	const endpoint = "https://test.invalid"
	const eligible = `{"type":"text","text":"retained answer","signature":"opaque","future":{"integer":9007199254740993,"decimal":1.2300e+09}}`
	const thinking = `{"type":"thinking","thinking":"secret","signature":"keep-signature"}`
	const redacted = `{"type":"redacted_thinking","data":"keep-data"}`
	blocks := []model.JSON{model.NewJSON([]byte(eligible)), model.NewJSON([]byte(thinking)), model.NewJSON([]byte(redacted))}
	nativeMessage := model.NewMessage(model.MessageInput{Role: model.Assistant, Replay: model.NewReplay("anthropic", "configured", endpoint, blocks)})
	notice := model.NewMessage(model.MessageInput{Role: model.User, Text: "notice"})
	requests := []model.Request{
		model.NewRequest(model.RequestInput{Messages: []model.Message{nativeMessage}, RequestOnlyMessages: []model.Message{notice}}),
		model.NewRequest(model.RequestInput{SystemPrompt: "fallback", RequestOnlyMessages: []model.Message{nativeMessage, notice}}),
	}
	var mu sync.Mutex
	calls := 0
	m, err := bindAnthropicModel(anthropic.ClientConfig{BaseURL: endpoint, Connection: providertest.Connection(t, "test"), HTTPClient: &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if cacheMarkerCount(body) != 1 {
			return nil, fmt.Errorf("wrong cache marker count")
		}
		var messages []struct {
			Content []json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(body["messages"], &messages); err != nil {
			return nil, err
		}
		var text map[string]json.RawMessage
		if err := json.Unmarshal(messages[0].Content[0], &text); err != nil {
			return nil, err
		}
		wantControl := json.RawMessage(`{"type":"ephemeral"}`)
		if body["system"] == nil {
			if !sameJSON(text["cache_control"], wantControl) {
				return nil, fmt.Errorf("native text missing cache marker: %s", text)
			}
			delete(text, "cache_control")
		} else {
			if text["cache_control"] != nil {
				return nil, fmt.Errorf("temporary native text cached")
			}
			var system []map[string]json.RawMessage
			if err := json.Unmarshal(body["system"], &system); err != nil {
				return nil, err
			}
			if len(system) != 1 || !sameJSON(system[0]["cache_control"], wantControl) {
				return nil, fmt.Errorf("system fallback missing cache marker: %s", body["system"])
			}
		}
		for _, block := range messages[len(messages)-1].Content {
			var notice map[string]json.RawMessage
			if err := json.Unmarshal(block, &notice); err != nil {
				return nil, err
			}
			if notice["cache_control"] != nil {
				return nil, fmt.Errorf("temporary notice cached")
			}
		}
		restored, _ := json.Marshal(text)
		if !sameJSON(restored, json.RawMessage(eligible)) || string(messages[0].Content[1]) != thinking || string(messages[0].Content[2]) != redacted {
			return nil, fmt.Errorf("native content changed: %s", messages[0].Content)
		}
		if string(text["future"]) != `{"integer":9007199254740993,"decimal":1.2300e+09}` {
			return nil, fmt.Errorf("numeric precision changed: %s", text["future"])
		}
		mu.Lock()
		calls++
		mu.Unlock()
		return providertest.JSONResponse(r, http.StatusOK, `{"stop_reason":"end_turn","content":[]}`), nil
	})}}, anthropic.ModelConfig{Model: "configured"})
	if err != nil {
		t.Fatal(err)
	}
	// Concurrent calls also expose shared-option and replay mutation under -race.
	var wg sync.WaitGroup
	for _, req := range requests {
		wg.Go(func() {
			if _, err := m.Generate(context.Background(), req); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if calls != 2 {
		t.Fatalf("calls=%d", calls)
	}
	for i, want := range []string{eligible, thinking, redacted} {
		if got := nativeMessage.Replay().Blocks().At(i).String(); got != want {
			t.Fatalf("retained block changed: %s", got)
		}
	}
}

func sameJSON(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	var left, right any
	da := json.NewDecoder(strings.NewReader(string(a)))
	da.UseNumber()
	db := json.NewDecoder(strings.NewReader(string(b)))
	db.UseNumber()
	if da.Decode(&left) != nil || db.Decode(&right) != nil {
		return false
	}
	l, _ := json.Marshal(left)
	r, _ := json.Marshal(right)
	return string(l) == string(r)
}

func cacheMarkerCount(body map[string]json.RawMessage) int { return len(cacheMarkedObjects(body)) }
func cacheMarkedObjects(body map[string]json.RawMessage) []map[string]json.RawMessage {
	var out []map[string]json.RawMessage
	var walk func(json.RawMessage)
	walk = func(raw json.RawMessage) {
		var object map[string]json.RawMessage
		if json.Unmarshal(raw, &object) == nil && object != nil {
			if _, ok := object["cache_control"]; ok {
				out = append(out, object)
			}
			for _, value := range object {
				walk(value)
			}
			return
		}
		var array []json.RawMessage
		if json.Unmarshal(raw, &array) == nil {
			for _, value := range array {
				walk(value)
			}
		}
	}
	raw, _ := json.Marshal(body)
	walk(raw)
	return out
}

// BenchmarkAnthropicHTTP measures one complete Generate call against a fixed fake.
// History construction is outside the timed loop and uses the real adapter.
func BenchmarkAnthropicHTTP(b *testing.B) {
	for _, tc := range []struct {
		name                            string
		rounds, signature, contextBytes int
	}{
		{name: "short"},
		{name: "history50", rounds: 50},
		{name: "reasoning128KiB", signature: 128 << 10},
		{name: "reasoning1MiB", signature: 1 << 20},
		{name: "context4MiB", contextBytes: 4 << 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			seed := true
			signature := strings.Repeat("a", tc.signature)
			final := fmt.Sprintf(`{"id":"message","type":"message","role":"assistant","model":"fake","stop_reason":"end_turn","content":[{"type":"thinking","thinking":"","signature":%q},{"type":"text","text":"done"}],"usage":{"input_tokens":3,"output_tokens":2}}`, signature)
			client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
					return nil, fmt.Errorf("unexpected endpoint")
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return nil, err
				}
				body := final
				if seed {
					body = `{"id":"seed","type":"message","role":"assistant","model":"fake","stop_reason":"tool_use","content":[{"type":"tool_use","id":"call","name":"echo","input":{}}],"usage":{"input_tokens":3,"output_tokens":2}}`
				}
				return providertest.JSONResponse(r, http.StatusOK, body), nil
			})}
			m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: providertest.Connection(b, "fake"), BaseURL: "https://benchmark.invalid", HTTPClient: client}, anthropic.ModelConfig{Model: "fake"})
			if err != nil {
				b.Fatal(err)
			}
			req := model.RequestInput{SystemPrompt: "benchmark", Tools: []model.ToolDefinition{providertest.ToolDefinition(model.ToolDefinitionInput{Name: "echo", Description: "Echo.", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}})}}
			for range tc.rounds {
				user := model.NewMessage(model.MessageInput{Role: model.User, Text: strings.Repeat("x", 256)})
				out, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{Messages: []model.Message{user}}))
				if err != nil || out.Message.ToolCalls().Len() != 1 {
					b.Fatalf("seed: %+v %v", out, err)
				}
				req.Messages = append(req.Messages, user, out.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: providertest.TextData(strings.Repeat("y", 4096))})}}))
			}
			req.Messages = append(req.Messages, model.NewMessage(model.MessageInput{Role: model.User, Text: "finish" + strings.Repeat("x", tc.contextBytes)}))
			seed = false
			frozen := model.NewRequest(req)
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.Generate(context.Background(), frozen)
				if err != nil || out.StopReason != model.Complete {
					b.Fatalf("generate: %+v %v", out, err)
				}
			}
		})
	}
}
