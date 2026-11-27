package provider_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/provider/openrouter"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestNativeImageUserAndToolResults(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	im, err := model.NewImage("image/png", encoded.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for _, vendor := range []string{"openai", "anthropic", "google", "openrouter"} {
		t.Run(vendor, func(t *testing.T) {
			parts := []model.ContentPart{{Text: "before"}, {Image: im}, {Text: "after"}}
			req := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Content: parts}), model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "call", Name: "capture", Arguments: json.RawMessage(`{}`)})}}), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "capture", Data: json.RawMessage(`{"hidden":"binary-secret"}`), Content: parts, Error: &model.ToolError{Message: "partial-error"}})}})}})
			calls := 0
			client := &http.Client{Transport: sharedTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				body, _ := io.ReadAll(r.Body)
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(body, &fields); err != nil {
					t.Fatal(err)
				}
				var wire map[string]any
				if err := json.Unmarshal(body, &wire); err != nil {
					t.Fatal(err)
				}
				var user, output []any
				var callID, resultID string
				asMap := func(v any) map[string]any { return v.(map[string]any) }
				switch vendor {
				case "openai":
					items := wire["input"].([]any)
					user = asMap(items[0])["content"].([]any)
					output = asMap(items[2])["output"].([]any)
					callID = asMap(items[1])["call_id"].(string)
					resultID = asMap(items[2])["call_id"].(string)
				case "anthropic":
					items := wire["messages"].([]any)
					user = asMap(items[0])["content"].([]any)
					call := asMap(asMap(items[1])["content"].([]any)[0])
					result := asMap(asMap(items[2])["content"].([]any)[0])
					callID = call["id"].(string)
					resultID = result["tool_use_id"].(string)
					output = result["content"].([]any)
					if result["is_error"] != true {
						t.Fatal("missing tool error flag")
					}
				case "google":
					items := wire["input"].([]any)
					user = asMap(items[0])["content"].([]any)
					output = asMap(items[2])["result"].([]any)
					callID = asMap(items[1])["id"].(string)
					resultID = asMap(items[2])["call_id"].(string)
					if asMap(items[2])["is_error"] != true || asMap(items[2])["name"] != "capture" {
						t.Fatal("missing tool error/name")
					}
				case "openrouter":
					items := wire["messages"].([]any)
					user = asMap(items[0])["content"].([]any)
					output = asMap(items[2])["content"].([]any)
					callID = asMap(asMap(items[1])["tool_calls"].([]any)[0])["id"].(string)
					resultID = asMap(items[2])["tool_call_id"].(string)
				}
				if callID == "" || resultID != callID {
					t.Fatalf("bad tool correlation %q %q", callID, resultID)
				}
				if len(user) != 3 || len(output) != 4 || asMap(user[0])["text"] != "before" || asMap(user[2])["text"] != "after" || asMap(output[0])["text"] != "before" || asMap(output[2])["text"] != "after" || !strings.Contains(asMap(output[3])["text"].(string), "partial-error") {
					t.Fatalf("bad ordered native blocks user=%v output=%v", user, output)
				}
				b64 := base64.StdEncoding.EncodeToString(encoded.Bytes())
				if strings.Count(string(body), b64) != 2 {
					t.Fatalf("want exactly two native images: %s", body)
				}
				if strings.Contains(string(body), "binary-secret") || !strings.Contains(string(body), "partial-error") {
					t.Fatalf("bad content projection: %s", body)
				}
				expected := map[string]string{"openai": "input_image", "anthropic": "image", "google": "image", "openrouter": "image_url"}[vendor]
				if !strings.Contains(string(body), `"type":"`+expected+`"`) {
					t.Fatalf("missing native image: %s", body)
				}
				reply := `{"status":"completed","output":[],"usage":{}}`
				if vendor == "anthropic" {
					reply = `{"type":"message","role":"assistant","content":[],"stop_reason":"end_turn","usage":{}}`
				}
				if vendor == "google" {
					reply = `{"status":"completed","steps":[],"usage":{}}`
				}
				if vendor == "openrouter" {
					reply = `{"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`
				}
				if strings.Contains(r.URL.Path, "input_tokens") || strings.Contains(r.URL.Path, "count_tokens") {
					reply = `{"input_tokens":17}`
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply)), Request: r}, nil
			})}
			t.Setenv("ZENLOOP_IMAGE_KEY", "fixture")
			connection := provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_IMAGE_KEY"}}
			var m model.Model
			var err error
			switch vendor {
			case "openai":
				m, err = bindOpenAIModel(openai.ClientConfig{Connection: connection, BaseURL: "https://image.invalid", HTTPClient: client}, openai.ModelConfig{Model: "test"})
			case "anthropic":
				m, err = bindAnthropicModel(anthropic.ClientConfig{Connection: connection, BaseURL: "https://image.invalid", HTTPClient: client}, anthropic.ModelConfig{Model: "test"})
			case "google":
				m, err = bindGoogleModel(google.ClientConfig{Connection: connection, BaseURL: "https://image.invalid", HTTPClient: client}, google.ModelConfig{Model: "test"})
			case "openrouter":
				var c *openrouter.Client
				c, err = openrouter.NewClient(openrouter.ClientConfig{Connection: connection, BaseURL: "https://image.invalid", HTTPClient: client})
				if err == nil {
					m, err = c.SelectModel(openrouter.ModelConfig{Model: "test"})
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = m.Generate(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			wantCalls := 1
			if vendor == "openai" || vendor == "anthropic" {
				counter := m.(model.InputTokenCounter)
				count, err := counter.CountInputTokens(t.Context(), req)
				if err != nil || !count.Known || count.Tokens != 17 {
					t.Fatalf("count=%+v err=%v", count, err)
				}
				wantCalls = 2
			}
			invalid := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, Content: []model.ContentPart{{Image: im}}})}})
			if _, err = m.Generate(t.Context(), invalid); err == nil || !strings.Contains(err.Error(), "unsupported") {
				t.Fatalf("assistant image silently accepted: %v", err)
			}
			if calls != wantCalls {
				t.Fatalf("calls=%d", calls)
			}
		})
	}
}
