package openai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func newResponseModel(t testing.TB, client *http.Client) *openai.Model {
	t.Helper()
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: "https://response.invalid/v1", HTTPClient: client}, openai.ModelConfig{Model: "configured"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func readResponseRequest(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	if r.Method != http.MethodPost || r.URL.Host != "response.invalid" || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer test-key" {
		return nil, fmt.Errorf("unexpected request: %s %s", r.Method, r.URL)
	}
	return io.ReadAll(r.Body)
}

func responseRequest() model.Request {
	return model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "inspect"})}})
}

func TestOpenAIResponseDiagnosticFields(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		want         model.Metadata
	}{
		{"present", `"id":"reported-id","model":"reported-model","service_tier":"future-tier","reasoning":{"context":"all_turns"},"stop_reason":"wire-stop","prompt_cache_diagnostics":{"future":9007199254740993},"input_transformations":[{"future":1.2300e+09}]`, model.Metadata{ResponseID: "reported-id", Model: "reported-model", ServiceTier: "future-tier", ReasoningContext: "all_turns", StopReason: "wire-stop", PromptCacheDiagnostics: json.RawMessage(`{"future":9007199254740993}`), InputTransformations: json.RawMessage(`[{"future":1.2300e+09}]`)}},
		{"missing", `"unused":true`, model.Metadata{StopReason: "completed"}},
		{"null", `"id":null,"model":null,"service_tier":null,"reasoning":null,"stop_reason":null,"prompt_cache_diagnostics":null,"input_transformations":null`, model.Metadata{StopReason: "completed", PromptCacheDiagnostics: json.RawMessage(`null`), InputTransformations: json.RawMessage(`null`)}},
		{"empty stop falls back", `"stop_reason":""`, model.Metadata{StopReason: "completed"}},
		{"coercible values stay absent", `"id":123,"model":true,"service_tier":42,"reasoning":{"context":false},"stop_reason":9`, model.Metadata{StopReason: "completed"}},
		{"unknown diagnostic shapes", `"prompt_cache_diagnostics":false,"input_transformations":{"future":[]}`, model.Metadata{StopReason: "completed", PromptCacheDiagnostics: json.RawMessage(`false`), InputTransformations: json.RawMessage(`{"future":[]}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			m := newResponseModel(t, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if _, err := readResponseRequest(r); err != nil {
					return nil, err
				}
				return requestReply(r, 200, `{"status":"completed","output":[],`+tc.fields+`}`), nil
			})})
			out, err := m.Generate(context.Background(), responseRequest())
			if err != nil || out.StopReason != model.Complete || calls != 1 {
				t.Fatalf("generate: %+v %v, calls=%d", out, err, calls)
			}
			if !reflect.DeepEqual(out.Metadata, tc.want) {
				t.Fatalf("metadata: got %+v; want %+v", out.Metadata, tc.want)
			}
		})
	}
}

func TestOpenAIResponseCounterPresenceAndSyntax(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		known       bool
		detail      bool
		want        int64
	}{
		{"missing", "", false, false, 0},
		{"null", "null", false, false, 0},
		{"zero", "0", true, true, 0},
		{"positive", "7", true, true, 7},
		{"maximum int64", "9223372036854775807", true, true, 9223372036854775807},
		{"negative input unknown; details retained", "-3", false, true, -3},
		{"numeric string", `"7"`, false, false, 0},
		{"boolean", "true", false, false, 0},
		{"exponent", "1e3", false, false, 0},
		{"decimal", "1.0", false, false, 0},
		{"overflow", "9223372036854775808", false, false, 0},
		{"object", `{}`, false, false, 0},
		{"array", `[]`, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, cached, reasoning := "", "", ""
			if tc.value != "" {
				input = `"input_tokens":` + tc.value + `,`
				cached = `"cached_tokens":` + tc.value + `,"cache_write_tokens":` + tc.value
				reasoning = `"reasoning_tokens":` + tc.value
			}
			reply := `{"status":"completed","output":[],"model":"reported","usage":{` + input + `"output_tokens":9,"total_tokens":10,"input_tokens_details":{` + cached + `},"output_tokens_details":{` + reasoning + `}}}`
			m := newResponseModel(t, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
				if _, err := readResponseRequest(r); err != nil {
					return nil, err
				}
				return requestReply(r, 200, reply), nil
			})})
			out, err := m.Generate(context.Background(), responseRequest())
			if err != nil {
				t.Fatal(err)
			}
			if (out.InputTokenCount != nil) != tc.known {
				t.Fatalf("input count presence: %+v", out.InputTokenCount)
			}
			if tc.known {
				want := model.TokenCount{Known: true, Tokens: tc.want, Provider: "openai", Model: "configured", Source: "reported_usage", Accuracy: "reported"}
				if *out.InputTokenCount != want {
					t.Fatalf("input count: %+v; want %+v", out.InputTokenCount, want)
				}
			}
			for name, got := range map[string]*int64{"cached": out.Usage.CachedInputTokens, "writes": out.Usage.CacheWriteTokens, "reasoning": out.Usage.ReasoningTokens} {
				if (got != nil) != tc.detail || got != nil && *got != tc.want {
					t.Fatalf("%s detail: %v; expected presence=%t value=%d", name, got, tc.detail, tc.want)
				}
			}
			if out.Usage.OutputTokens != 9 || out.Usage.TotalTokens != 10 || out.Metadata.Model != "reported" {
				t.Fatalf("reported totals, subset accounting, or model changed: %+v", out)
			}
		})
	}
}

func TestOpenAICacheCountersAreSubsetsOfInput(t *testing.T) {
	m := newResponseModel(t, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
		if _, err := readResponseRequest(r); err != nil {
			return nil, err
		}
		return requestReply(r, 200, `{"status":"completed","output":[],"usage":{"input_tokens":12000,"output_tokens":20,"total_tokens":12020,"input_tokens_details":{"cached_tokens":4000,"cache_write_tokens":7000}}}`), nil
	})})
	out, err := m.Generate(t.Context(), responseRequest())
	if err != nil {
		t.Fatal(err)
	}
	if out.Usage.InputTokens != 12000 || out.Usage.TotalTokens != 12020 || out.InputTokenCount == nil || out.InputTokenCount.Tokens != 12000 {
		t.Fatalf("cache subsets changed input totals: %+v", out)
	}
	if out.Usage.CachedInputTokens == nil || *out.Usage.CachedInputTokens != 4000 || out.Usage.CacheWriteTokens == nil || *out.Usage.CacheWriteTokens != 7000 {
		t.Fatalf("cache subsets missing: %+v", out.Usage)
	}
}

func TestOpenAIResponseDiagnosticsOwnTheirJSON(t *testing.T) {
	native := `[{"type":"reasoning","id":"reasoning","summary":[],"encrypted_content":"private-signature","future":{"number":9007199254740993}},{"type":"message","id":"message","role":"assistant","status":"completed","phase":"final_answer","content":[{"type":"output_text","text":"done","annotations":[]}]}]`
	reply := `{"status":"completed","output":` + native + `,"prompt_cache_diagnostics":{"cache":"kept"},"input_transformations":[{"type":"kept"}]}`
	var sent [][]byte
	m := newResponseModel(t, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
		body, err := readResponseRequest(r)
		if err != nil {
			return nil, err
		}
		sent = append(sent, body)
		return requestReply(r, 200, reply), nil
	})})
	first, err := m.Generate(context.Background(), responseRequest())
	if err != nil {
		t.Fatal(err)
	}
	first.Metadata.PromptCacheDiagnostics[0] = '['
	first.Metadata.InputTransformations[0] = '{'
	req := responseRequest()
	{
		input := req.Input()
		input.Messages = append(input.Messages, first.Message, model.NewMessage(model.MessageInput{Role: model.User, Text: "continue"}))
		req = model.NewRequest(input)
	}
	second, err := m.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if string(second.Metadata.PromptCacheDiagnostics) != `{"cache":"kept"}` || string(second.Metadata.InputTransformations) != `[{"type":"kept"}]` {
		t.Fatal("mutating returned diagnostics changed another response")
	}
	input := requestJSON(t, sent[1]).(map[string]any)["input"].([]any)
	if !reflect.DeepEqual(input[1:3], requestJSON(t, []byte(native))) {
		t.Fatal("mutating diagnostics changed native replay")
	}
	metadata, err := json.Marshal(second.Metadata)
	if err != nil || bytes.Contains(metadata, []byte("private-signature")) {
		t.Fatal("opaque reasoning leaked into diagnostics")
	}
}
