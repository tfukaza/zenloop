package typesafe_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/typesafe"
)

const mixedResponse = `{"model":"jev-1.14.0","answers":{"billing":{"type":"noul","noul":0.98},"route":{"type":"choice","choice":"billing","confidence":0,"probabilities":{"billing":0.8,"other":0.2}},"urgency":{"type":"score","score":1.7,"confidence":0.55,"legend":{"0":"low","1":"medium","2":"high"},"probabilities":{"0":0.1,"1":0.1,"2":0.8}},"mug":{"type":"box","box":{"top":0.1,"left":0.2,"right":0.8,"bottom":0.9},"confidence":0.92}},"usage":{"input_tokens":120,"output_tokens":12},"future":{"precise":9007199254740993}}`

func decisionRequest() typesafe.DecisionRequest {
	return typesafe.DecisionRequest{State: json.RawMessage(`{"id":9007199254740993,"photo":"p"}`), Questions: map[string]typesafe.DecisionQuestion{
		"billing": {Type: "noul", Instructions: json.RawMessage(`"Billing?"`)},
		"route":   {Type: "choice", Instructions: json.RawMessage(`{"question":"Route?"}`), Criteria: json.RawMessage(`{"billing":"Money","other":"Other"}`)},
		"urgency": {Type: "score", Instructions: json.RawMessage(`"Urgency?"`), Criteria: json.RawMessage(`["low","medium","high"]`)},
		"mug":     {Type: "box", Instructions: json.RawMessage(`"Locate mug in p"`)},
	}, Assets: map[string]typesafe.DecisionAsset{"p": {Type: "image", Format: "png", DataBase64: "aGVsbG8="}}}
}

func TestDecisionNativeContract(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer sentinel" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("TypeSafe-Danger-Zone-Images") != "true" || r.Header.Get("TypeSafe-Danger-Zone-Long-Context") != "true" {
			t.Error("missing opt-in headers")
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "9007199254740993") || !strings.Contains(string(body), `"data_base64":"aGVsbG8="`) || !strings.Contains(string(body), `"custom":{"enabled":true}`) {
			t.Errorf("native fields lost: %s", body)
		}
		var wire struct {
			Model     string
			State     json.RawMessage
			Assets    map[string]typesafe.DecisionAsset
			Questions map[string]typesafe.DecisionQuestion
		}
		if err := json.Unmarshal(body, &wire); err != nil || wire.Model != "jev-1.14.0" || len(wire.Questions) != 4 {
			t.Errorf("wire=%s err=%v", body, err)
		}
		expected := decisionRequest()
		if !reflect.DeepEqual(wire.Questions, expected.Questions) || !reflect.DeepEqual(wire.Assets, expected.Assets) || string(wire.State) != string(expected.State) {
			t.Errorf("wire differs: %s", body)
		}
		io.WriteString(w, mixedResponse)
	}))
	defer server.Close()
	authCalls := 0
	client, err := typesafe.NewClient(typesafe.ClientConfig{BaseURL: server.URL + "/v1", Connection: provider.ConnectionConfig{Authenticate: func(ctx context.Context, r *http.Request) error {
		authCalls++
		r.Header.Set("Authorization", "Bearer sentinel")
		return nil
	}}})
	if err != nil {
		t.Fatal(err)
	}
	extra := map[string]json.RawMessage{"custom": json.RawMessage(`{"enabled":true}`)}
	m, err := client.SelectDecisionModel(typesafe.DecisionModelConfig{Model: "jev-1.14.0", Options: typesafe.DecisionOptions{Images: true, LongContext: true, ExtraBody: extra}})
	if err != nil {
		t.Fatal(err)
	}
	extra["custom"][11] = 'f'
	if calls.Load() != 0 || authCalls != 0 {
		t.Fatal("selection performed I/O")
	}
	request := decisionRequest()
	before, _ := json.Marshal(request)
	response, err := m.Decide(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(request)
	if string(before) != string(after) {
		t.Fatal("request mutated")
	}
	if response.Model != "jev-1.14.0" || response.Usage.InputTokens != 120 || response.Usage.OutputTokens != 12 {
		t.Fatalf("bad metadata: %+v", response)
	}
	if *response.Answers["billing"].Noul != 0.98 || response.Answers["billing"].Confidence != nil || *response.Answers["route"].Confidence != 0 || *response.Answers["urgency"].Score != 1.7 || response.Answers["mug"].Box.Left != 0.2 {
		t.Fatalf("bad answers: %+v", response.Answers)
	}
	if *response.Answers["route"].Choice != "billing" || response.Answers["route"].Probabilities["billing"] != 0.8 || response.Answers["urgency"].Probabilities["2"] != 0.8 || string(response.Answers["urgency"].Legend["2"]) != `"high"` || response.Answers["mug"].Box.Top != 0.1 || response.Answers["mug"].Box.Bottom != 0.9 || response.Answers["mug"].Box.Right != 0.8 {
		t.Fatal("native answers lost fields")
	}
	if !strings.Contains(string(response.Raw), "9007199254740993") {
		t.Fatal("raw response lost precision")
	}
	if calls.Load() != 1 || authCalls != 1 {
		t.Fatal("unexpected calls")
	}
}

func TestDecisionErrorsAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		api        bool
	}{{"rate limit", `{"error":{"message":"slow down","type":"rate_limit"}}`, 429, true}, {"malformed", `{`, 200, false}, {"missing answer", `{"model":"jev","answers":{},"usage":{"input_tokens":1,"output_tokens":0}}`, 200, false}} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			client, err := typesafe.NewClient(typesafe.ClientConfig{BaseURL: server.URL, Connection: provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { return nil }}})
			if err != nil {
				t.Fatal(err)
			}
			m, err := client.SelectDecisionModel(typesafe.DecisionModelConfig{Model: "jev", Options: typesafe.DecisionOptions{Images: true}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.Decide(t.Context(), decisionRequest())
			if err == nil {
				t.Fatal("expected error")
			}
			var api *provider.APIError
			if tc.api && (!errors.As(err, &api) || api.StatusCode != 429) {
				t.Fatalf("wrong error %v", err)
			}
			if calls.Load() != 1 {
				t.Fatal("retried")
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err = m.Decide(ctx, decisionRequest())
			if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
				t.Fatalf("cancellation %v calls %d", err, calls.Load())
			}
		})
	}
}

func TestDecisionConcurrentCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, mixedResponse) }))
	defer server.Close()
	client, err := typesafe.NewClient(typesafe.ClientConfig{BaseURL: server.URL, Connection: provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { return nil }}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := client.SelectDecisionModel(typesafe.DecisionModelConfig{Model: "jev", Options: typesafe.DecisionOptions{Images: true}})
	if err != nil {
		t.Fatal(err)
	}
	request := decisionRequest()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			response, err := m.Decide(t.Context(), request)
			if err != nil {
				t.Error(err)
				return
			}
			response.Answers["route"].Probabilities["billing"] = 0
			response.Raw[0] = ' '
		})
	}
	wg.Wait()
}

func TestClientBaseURLErrorsNameTheProvider(t *testing.T) {
	authenticate := func(context.Context, *http.Request) error { return nil }
	for _, tc := range []struct {
		name, want string
		config     typesafe.ClientConfig
	}{
		{"gateway override", "typesafe: gateway mode forbids base URL overrides", typesafe.ClientConfig{BaseURL: "https://other.example", Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: "https://gateway.example/route", Authenticate: authenticate}}}},
		{"invalid base URL", "typesafe: base URL must be an HTTP(S) URL without credentials, query, or fragment", typesafe.ClientConfig{BaseURL: "ftp://provider.example", Connection: provider.ConnectionConfig{Authenticate: authenticate}}},
		{"invalid connection", "gateway authentication must be explicit", typesafe.ClientConfig{Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: "https://gateway.example/route"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := typesafe.NewClient(tc.config); err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestDecisionValidationAndDefaults(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("TypeSafe-Danger-Zone-Images") != "" || r.Header.Get("TypeSafe-Danger-Zone-Long-Context") != "" {
			t.Error("unexpected experimental headers")
		}
		io.WriteString(w, `{"model":"jev","answers":{"q":{"type":"noul","noul":0}},"usage":{"input_tokens":0,"output_tokens":0}}`)
	}))
	defer server.Close()
	client, err := typesafe.NewClient(typesafe.ClientConfig{BaseURL: server.URL, Connection: provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { return nil }}})
	if err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []typesafe.DecisionModelConfig{{}, {Model: "jev", Options: typesafe.DecisionOptions{ExtraBody: map[string]json.RawMessage{"model": json.RawMessage(`"other"`)}}}} {
		if _, err := client.SelectDecisionModel(cfg); err == nil {
			t.Fatal("invalid config accepted")
		}
	}
	m, err := client.SelectDecisionModel(typesafe.DecisionModelConfig{Model: "jev"})
	if err != nil {
		t.Fatal(err)
	}
	good := typesafe.DecisionRequest{State: json.RawMessage(`"hello"`), Questions: map[string]typesafe.DecisionQuestion{"q": {Type: "noul", Instructions: json.RawMessage(`"Greeting?"`)}}}
	for _, bad := range []typesafe.DecisionRequest{
		{State: json.RawMessage(`{`), Questions: good.Questions},
		{State: json.RawMessage(`true`), Questions: good.Questions},
		{State: good.State},
		{State: good.State, Questions: map[string]typesafe.DecisionQuestion{"q": {Type: "future"}}},
		{State: good.State, Questions: map[string]typesafe.DecisionQuestion{"q": {Type: "choice", Instructions: json.RawMessage(`"Choose"`)}}},
		{State: good.State, Questions: map[string]typesafe.DecisionQuestion{"q": {Type: "score", Instructions: json.RawMessage(`"Rate"`)}}},
		{State: good.State, Questions: map[string]typesafe.DecisionQuestion{"q": {Type: "score", Criteria: json.RawMessage(`[null]`)}}},
		{State: good.State, Questions: map[string]typesafe.DecisionQuestion{"q": {Type: "box", Instructions: json.RawMessage(`"Find"`)}}},
	} {
		if _, err := m.Decide(t.Context(), bad); err == nil {
			t.Errorf("invalid request accepted %+v", bad)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid request sent")
	}
	first, err := m.Decide(t.Context(), good)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Decide(t.Context(), good)
	if err != nil {
		t.Fatal(err)
	}
	*first.Answers["q"].Noul = 1
	first.Raw[0] = ' '
	if *second.Answers["q"].Noul != 0 || second.Raw[0] != '{' {
		t.Fatal("responses alias")
	}
}

func TestDecisionAuthenticationFailure(t *testing.T) {
	sentinel := errors.New("credential sentinel")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer server.Close()
	client, err := typesafe.NewClient(typesafe.ClientConfig{BaseURL: server.URL, Connection: provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { return sentinel }}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := client.SelectDecisionModel(typesafe.DecisionModelConfig{Model: "jev"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Decide(t.Context(), typesafe.DecisionRequest{State: json.RawMessage(`"hello"`), Questions: map[string]typesafe.DecisionQuestion{"q": {Type: "noul", Instructions: json.RawMessage(`"Hello?"`)}}})
	if !errors.Is(err, sentinel) || calls.Load() != 0 {
		t.Fatalf("auth error=%v requests=%d", err, calls.Load())
	}
}

func TestDecisionNullableAndStructuredNativeFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

		var body struct {
			Questions map[string]map[string]json.RawMessage `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if string(body.Questions["c"]["criteria"]) != `{"a":null}` || string(body.Questions["s"]["criteria"]) != `[{"id":9007199254740993}]` || string(body.Questions["n"]["criteria"]) != `{"true":null}` || string(body.Questions["b"]["instructions"]) != "null" {
			t.Errorf("native nullable fields lost: %+v", body)
		}
		if _, exists := body.Questions["c"]["instructions"]; exists {
			t.Error("absent instructions emitted")
		}
		io.WriteString(w, `{"model":"jev","answers":{"c":{"type":"choice","choice":"a","confidence":0,"probabilities":{"a":1}},"s":{"type":"score","score":0,"confidence":0,"legend":{"0":{"id":9007199254740993}},"probabilities":{"0":1}},"n":{"type":"noul","noul":0},"b":{"type":"box","box":{"top":0,"bottom":1,"left":0,"right":1},"confidence":null}},"usage":{"input_tokens":0,"output_tokens":0}}`)
	}))
	defer server.Close()
	client, err := typesafe.NewClient(typesafe.ClientConfig{BaseURL: server.URL, Connection: provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { return nil }}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := client.SelectDecisionModel(typesafe.DecisionModelConfig{Model: "jev", Options: typesafe.DecisionOptions{Images: true}})
	if err != nil {
		t.Fatal(err)
	}
	response, err := m.Decide(t.Context(), typesafe.DecisionRequest{State: json.RawMessage(`"photo"`), Assets: map[string]typesafe.DecisionAsset{"photo": {Type: "image", Format: "png", DataBase64: "aA=="}}, Questions: map[string]typesafe.DecisionQuestion{
		"c": {Type: "choice", Criteria: json.RawMessage(`{"a":null}`)}, "s": {Type: "score", Criteria: json.RawMessage(`[{"id":9007199254740993}]`)}, "n": {Type: "noul", Criteria: json.RawMessage(`{"true":null}`)}, "b": {Type: "box", Instructions: json.RawMessage(`null`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Answers["b"].Confidence != nil || string(response.Answers["s"].Legend["0"]) != `{"id":9007199254740993}` {
		t.Fatalf("native shape lost: %+v", response)
	}
	if _, err := m.Decide(nil, decisionRequest()); err == nil {
		t.Fatal("nil context accepted")
	}
}

func TestDecisionNativeErrorDetails(t *testing.T) {
	for _, detail := range []string{`"bad state"`, `[{"loc":["body","state"],"msg":"invalid state"}]`} {
		t.Run(detail, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(422)
				io.WriteString(w, `{"detail":`+detail+`}`)
			}))
			defer server.Close()
			client, err := typesafe.NewClient(typesafe.ClientConfig{BaseURL: server.URL, Connection: provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { return nil }}})
			if err != nil {
				t.Fatal(err)
			}
			m, err := client.SelectDecisionModel(typesafe.DecisionModelConfig{Model: "jev", Options: typesafe.DecisionOptions{Images: true}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.Decide(t.Context(), decisionRequest())
			var api *provider.APIError
			if !errors.As(err, &api) || api.StatusCode != 422 || !strings.Contains(api.Message, "state") {
				t.Fatalf("native error lost: %v", err)
			}
		})
	}
}

func TestDecisionRejectsIncompleteResponse(t *testing.T) {
	for _, body := range []string{
		`{"model":"jev","answers":{"q":{"type":"noul","noul":0}},"usage":{}}`,
		`{"model":"jev","answers":{"q":{"type":"noul","noul":0}},"usage":{"input_tokens":0}}`,
		`{"model":"jev","answers":{"q":{"type":"noul","noul":0}},"usage":{"input_tokens":null,"output_tokens":0}}`,
		`{"model":"jev","answers":{"q":{"type":"box","box":{},"confidence":null}},"usage":{"input_tokens":0,"output_tokens":0}}`,
		`{"model":"jev","answers":{"q":{"type":"box","box":{"top":0,"left":0,"bottom":1,"right":1}}},"usage":{"input_tokens":0,"output_tokens":0}}`,
	} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
			defer server.Close()
			client, err := typesafe.NewClient(typesafe.ClientConfig{BaseURL: server.URL, Connection: provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { return nil }}})
			if err != nil {
				t.Fatal(err)
			}
			m, err := client.SelectDecisionModel(typesafe.DecisionModelConfig{Model: "jev", Options: typesafe.DecisionOptions{Images: true}})
			if err != nil {
				t.Fatal(err)
			}
			request := decisionRequest()
			request.Questions = map[string]typesafe.DecisionQuestion{"q": {Type: "box"}}
			if strings.Contains(body, `"noul"`) {
				request.Questions["q"] = typesafe.DecisionQuestion{Type: "noul"}
			}
			if _, err := m.Decide(t.Context(), request); err == nil {
				t.Fatal("incomplete response accepted")
			}
		})
	}
}
