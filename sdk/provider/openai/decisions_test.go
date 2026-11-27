package openai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func decisionRequest() openai.DecisionRequest {
	return openai.DecisionRequest{Input: openai.DecisionInput{Text: new("evidence")}, Questions: []openai.DecisionQuestion{{Type: "predicate", Name: "valid", Instructions: openai.DecisionContent{Text: new("Valid?")}}}}
}

func TestDecisionNativeRoundTrip(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/decisions" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if string(body["model"]) != `"native-model"` || string(body["prompt_cache_key"]) != `"fixed"` || string(body["safety_identifier"]) != `"user"` {
			t.Errorf("unexpected body: %s", body)
		}
		assertJSON := func(label string, got json.RawMessage, expected string) {
			t.Helper()
			decode := func(data string) any {
				var v any
				d := json.NewDecoder(strings.NewReader(data))
				d.UseNumber()
				if err := d.Decode(&v); err != nil {
					t.Error(err)
				}
				return v
			}
			if !reflect.DeepEqual(decode(string(got)), decode(expected)) {
				t.Errorf("%s wire mismatch: %s", label, got)
			}
		}
		assertJSON("input", body["input"], `[
 {"type":"message","role":"user","content":[{"type":"input_json","data":{"id":9007199254740993}},{"type":"input_text","text":""},{"type":"input_image","image_url":"data:image/png;base64,aA=="}]},
 {"type":"function_call","call_id":"call","name":"lookup","arguments":"{\"id\":9007199254740993}"},
 {"type":"function_call_output","call_id":"call","output":"done"}
 ]`)
		assertJSON("questions", body["questions"], `[
 {"type":"predicate","name":"valid","instructions":"Valid?"},
 {"type":"choice","name":"route","instructions":[{"type":"input_image","image_url":"https://example.org/image.png"}],"choices":[{"value":false},{"value":"false"}]},
 {"type":"score","name":"quality","instructions":"Quality?","levels":[{"label":"bad"},{"label":"good"}]},
 {"type":"predicate","instructions":"Refuse?"}
 ]`)
		for _, key := range []string{"max_output_tokens", "store", "include", "reasoning"} {
			if _, ok := body[key]; ok {
				t.Errorf("generation setting leaked: %s", key)
			}
		}
		if !bytes.Contains(body["input"], []byte(`"text":""`)) {
			t.Errorf("required empty text lost: %s", body["input"])
		}
		if !bytes.Contains(body["input"], []byte("9007199254740993")) {
			t.Errorf("JSON precision lost: %s", body["input"])
		}
		fmt.Fprint(w, `{"model":"native-model","answers":[{"type":"predicate","name":"valid","probability":0},{"type":"choice","name":"route","choice":false,"confidence":0.9,"probabilities":[{"value":false,"probability":0.9}]},{"type":"score","name":"quality","score":1.4,"confidence":0.8,"probabilities":[{"label":"good","value":2,"probability":0.7}]},{"type":"refusal","name":null}],"usage":{"input_tokens":17,"output_tokens":3,"total_tokens":20,"input_tokens_details":{"cached_tokens":0}},"future":9007199254740993}`)
	}))
	defer server.Close()
	authCalls := 0
	client, err := openai.NewClient(openai.ClientConfig{BaseURL: server.URL, Connection: provider.ConnectionConfig{Authenticate: func(_ context.Context, r *http.Request) error {
		authCalls++
		r.Header.Set("Authorization", "Bearer secret")
		return nil
	}}})
	if err != nil {
		t.Fatal(err)
	}
	options := openai.DecisionOptions{PromptCacheKey: "fixed", ExtraBody: map[string]json.RawMessage{"safety_identifier": json.RawMessage(`"user"`)}}
	m, err := client.SelectDecisionModel(openai.DecisionModelConfig{Model: "native-model", Options: options})
	if err != nil {
		t.Fatal(err)
	}
	options.ExtraBody["safety_identifier"] = json.RawMessage(`"mutated"`)
	if authCalls != 0 || calls.Load() != 0 {
		t.Fatal("selection performed I/O")
	}
	req := decisionRequest()
	req.Input = openai.DecisionInput{Items: []openai.DecisionInputItem{
		{Type: "message", Role: "user", Content: &openai.DecisionContent{Parts: []openai.DecisionPart{{Type: "input_json", Data: json.RawMessage(`{"id":9007199254740993}`)}, {Type: "input_text", Text: ""}, {Type: "input_image", ImageURL: "data:image/png;base64,aA=="}}}},
		{Type: "function_call", CallID: "call", Name: "lookup", Arguments: new(`{"id":9007199254740993}`)},
		{Type: "function_call_output", CallID: "call", Output: &openai.DecisionContent{Text: new("done")}},
	}}
	req.Questions = append(req.Questions,
		openai.DecisionQuestion{Type: "choice", Name: "route", Instructions: openai.DecisionContent{Parts: []openai.DecisionPart{{Type: "input_image", ImageURL: "https://example.org/image.png"}}}, Choices: []openai.DecisionChoice{{Value: json.RawMessage(`false`)}, {Value: json.RawMessage(`"false"`)}}},
		openai.DecisionQuestion{Type: "score", Name: "quality", Instructions: openai.DecisionContent{Text: new("Quality?")}, Levels: []openai.DecisionLevel{{Label: "bad"}, {Label: "good"}}},
		openai.DecisionQuestion{Type: "predicate", Instructions: openai.DecisionContent{Text: new("Refuse?")}})
	response, err := m.Decide(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if *response.Answers[0].Probability != 0 || string(response.Answers[1].Choice) != "false" || *response.Answers[2].Score != 1.4 || response.Answers[3].Type != "refusal" || response.Answers[3].Name != nil {
		t.Fatalf("answers: %+v", response.Answers)
	}
	choice, score := response.Answers[1], response.Answers[2]
	if choice.Confidence == nil || *choice.Confidence != 0.9 || len(choice.Probabilities) != 1 || string(choice.Probabilities[0].Value) != "false" || choice.Probabilities[0].Probability != 0.9 {
		t.Fatalf("choice distribution: %+v", choice)
	}
	if score.Confidence == nil || *score.Confidence != 0.8 || len(score.Probabilities) != 1 || string(score.Probabilities[0].Value) != "2" || score.Probabilities[0].Label != "good" || score.Probabilities[0].Probability != 0.7 {
		t.Fatalf("score distribution: %+v", score)
	}
	if response.Answers[0].Confidence != nil || response.Answers[3].Probability != nil || response.Answers[3].Score != nil {
		t.Fatal("absent answer fields synthesized")
	}
	if response.Usage.OutputTokens != 3 || response.Usage.TotalTokens != 20 {
		t.Fatalf("native totals: %+v", response.Usage)
	}
	if response.Usage.InputTokens != 17 || response.Usage.InputTokensDetails.CachedTokens == nil || *response.Usage.InputTokensDetails.CachedTokens != 0 || response.Usage.InputTokensDetails.CacheWriteTokens != nil {
		t.Fatalf("usage: %+v", response.Usage)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(response.Raw, &raw); err != nil || string(raw["future"]) != "9007199254740993" {
		t.Fatalf("raw: %s", response.Raw)
	}
	if calls.Load() != 1 {
		t.Fatal("extra HTTP calls")
	}
}

func TestDecisionErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"malformed", "{", 200}, {"missing", `{"model":"m"}`, 200},
		{"null choice", `{"model":"m","answers":[{"type":"choice","name":"valid","choice":null,"confidence":0,"probabilities":[]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`, 200},
		{"missing usage totals", `{"model":"m","answers":[{"type":"predicate","name":"valid","probability":0}],"usage":{}}`, 200},
		{"wrong answer name", `{"model":"m","answers":[{"type":"predicate","name":"wrong","probability":0}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`, 200}, {"rate", `{"error":{"message":"slow","code":"rate_limit"}}`, 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer s.Close()
			c, _ := openai.NewClient(openai.ClientConfig{BaseURL: s.URL, Connection: provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { return nil }}})
			m, err := c.SelectDecisionModel(openai.DecisionModelConfig{Model: "m"})
			if err != nil {
				t.Fatal(err)
			}
			req := decisionRequest()
			if tc.name == "null choice" {
				req.Questions[0].Type = "choice"
				req.Questions[0].Choices = []openai.DecisionChoice{{Value: json.RawMessage(`true`)}, {Value: json.RawMessage(`false`)}}
			}
			if _, err = m.Decide(t.Context(), req); err == nil {
				t.Fatal("wanted error")
			}
			if tc.status == 429 {
				var api *provider.APIError
				if !errors.As(err, &api) || api.StatusCode != 429 {
					t.Fatalf("error: %v", err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err = m.Decide(ctx, decisionRequest()); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatal("unexpected requests")
			}
		})
	}
}

func TestDecisionValidation(t *testing.T) {
	c, _ := openai.NewClient(openai.ClientConfig{Connection: provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { t.Error("authentication on invalid request"); return nil }}})
	if _, err := c.SelectDecisionModel(openai.DecisionModelConfig{}); err == nil {
		t.Fatal("empty model accepted")
	}
	if _, err := c.SelectDecisionModel(openai.DecisionModelConfig{Model: "m", Options: openai.DecisionOptions{ExtraBody: map[string]json.RawMessage{"model": json.RawMessage(`"other"`)}}}); err == nil {
		t.Fatal("reserved override accepted")
	}
	m, _ := c.SelectDecisionModel(openai.DecisionModelConfig{Model: "m"})
	for _, typ := range []string{"", "other", "choice", "score"} {
		req := decisionRequest()
		req.Questions[0].Type = typ
		if _, err := m.Decide(t.Context(), req); err == nil {
			t.Fatalf("accepted %q", typ)
		}
	}
}

func TestDecisionConcurrentOwnershipAndGeneration(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/responses" {
			fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"generated"}]}]}`)
			return
		}
		var body struct {
			Input string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		fmt.Fprintf(w, `{"model":%q,"answers":[{"type":"predicate","name":"valid","probability":0.5}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`, body.Input)
	}))
	defer server.Close()
	c, err := openai.NewClient(openai.ClientConfig{BaseURL: server.URL, Connection: provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { return nil }}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.SelectDecisionModel(openai.DecisionModelConfig{Model: "decision"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	outputs := make([]openai.DecisionResponse, 2)
	for i := range outputs {
		wg.Go(func() {
			req := decisionRequest()
			req.Input.Text = new(fmt.Sprint(i))
			out, err := m.Decide(t.Context(), req)
			if err != nil {
				t.Error(err)
				return
			}
			outputs[i] = out
		})
	}
	wg.Wait()
	if outputs[0].Model != "0" || outputs[1].Model != "1" {
		t.Fatalf("crossed requests: %+v", outputs)
	}
	*outputs[0].Answers[0].Probability = 1
	outputs[0].Raw[0] = 'x'
	if *outputs[1].Answers[0].Probability != 0.5 || outputs[1].Raw[0] != '{' {
		t.Fatal("responses share mutable storage")
	}
	generator, err := c.SelectModel(openai.ModelConfig{Model: "generation"})
	if err != nil {
		t.Fatal(err)
	}
	generated, err := generator.Generate(t.Context(), model.NewRequest(model.RequestInput{}))
	if err != nil || generated.Message.Text() != "generated" {
		t.Fatalf("generation: %v %v", generated, err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls: %d", calls.Load())
	}
}
