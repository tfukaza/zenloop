package anthropic_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
)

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
			m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "test"), HTTPClient: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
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
					return reply(r, `{"input_tokens":42}`), nil
				}
				if !sameJSON(body["cache_control"], json.RawMessage(tc.want)) {
					return nil, fmt.Errorf("cache_control=%s, want %s", body["cache_control"], tc.want)
				}
				return reply(r, `{"stop_reason":"end_turn","content":[]}`), nil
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
		if _, err := bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "test")}, anthropic.ModelConfig{Model: "configured", Options: options}); err == nil {
			t.Fatalf("invalid cache options accepted: %+v", options)
		}
	}
}

func TestRequestOnlyNoticeCacheBoundary(t *testing.T) {
	tool := testToolDefinition(model.ToolDefinitionInput{Name: "echo", Description: "Echo", Parameters: map[string]any{"type": "object"}})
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
			m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "test"), HTTPClient: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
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
					return reply(r, `{"input_tokens":42}`), nil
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
				return reply(r, `{"stop_reason":"end_turn","content":[]}`), nil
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
	m, err := bindAnthropicModel(anthropic.ClientConfig{BaseURL: endpoint, Connection: testConnection(t, "test"), HTTPClient: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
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
		return reply(r, `{"stop_reason":"end_turn","content":[]}`), nil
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
