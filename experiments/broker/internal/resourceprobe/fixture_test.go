package resourceprobe_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/experiments/broker/internal/resourceprobe"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestNativeFixtureThroughSDK(t *testing.T) {
	t.Setenv("ZENLOOP_RESOURCEPROBE_KEY", "test-key")
	for _, provider := range []string{"openai", "anthropic", "google", "inception"} {
		t.Run(provider, func(t *testing.T) {
			rounds := 2
			if provider == "openai" {
				rounds = 50
			}
			fixture := resourceprobe.NewFixture()
			registerFixture(t, fixture, "probe-roundtrip", rounds)
			server := httptest.NewServer(fixture)
			t.Cleanup(server.Close)
			m, err := resourceprobe.Model(provider, "probe-roundtrip", server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			var toolCalls atomic.Int32
			echo := tooltest.Fixture{
				Spec: tool.Definition{Name: "bench_echo", Parameters: map[string]any{
					"type": "object", "properties": map[string]any{"round": map[string]any{"type": "integer"}},
					"required": []string{"round"}, "additionalProperties": false,
				}, OutputSchema: tool.TextSchema()},
				Fn: func(_ tool.Context, raw json.RawMessage) (json.RawMessage, error) {
					var input struct {
						Round int `json:"round"`
					}
					if err := json.Unmarshal(raw, &input); err != nil {
						return nil, err
					}
					want := int(toolCalls.Add(1)) - 1
					if input.Round != want {
						return nil, fmt.Errorf("tool round %d, want %d", input.Round, want)
					}
					prefix := fmt.Sprintf("tool round %d:", input.Round)
					return tool.Text(prefix + strings.Repeat("x", 4096-len(prefix))), nil
				},
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			session, err := sdk.NewSession(ctx, &sdk.Agent{
				Parameters: agentctx.AgentParameters{Model: m, SystemPrompt: "Resource probe for probe-roundtrip"}, Tools: []tool.Tool{echo},
			}, sdk.SessionConfig{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close(context.Background()) })
			for round := range rounds {
				err = session.Start(fmt.Sprintf("probe round %d", round))
				if err != nil {
					t.Fatal(err)
				}
				result, err := session.Wait(ctx)
				if err != nil || result.Text != fmt.Sprintf("done %d", round) || result.ModelCalls != 2 || result.ToolCalls != 1 {
					t.Fatalf("round %d: result=%+v err=%v", round, result, err)
				}
			}
			history := session.History()
			if history.Len() != 4*rounds || int(toolCalls.Load()) != rounds {
				t.Fatalf("history=%d tool calls=%d, want %d/%d", history.Len(), toolCalls.Load(), 4*rounds, rounds)
			}
			roles := []model.Role{model.User, model.Assistant, model.Tool, model.Assistant}
			for i, message := range history.All() {
				if message.Role() != roles[i%4] {
					t.Fatalf("history[%d] role=%s", i, message.Role())
				}
				if i%4 == 1 && message.Replay().Empty() {
					t.Fatalf("history[%d] lost native replay", i)
				}
				if i%4 == 2 {
					var data struct {
						Text string `json:"text"`
					}
					if message.ToolResults().Len() != 1 || message.ToolResults().At(0).Data().Decode(&data) != nil || len(data.Text) != 4096 {
						t.Fatalf("history[%d] lost exact tool payload", i)
					}
				}
			}
			stats := fixture.Snapshot(true)
			if len(stats.Errors) != 0 || stats.Requests != 2*rounds || stats.ToolCalls != rounds || stats.Completions != rounds || stats.Models != 1 {
				t.Fatalf("fixture evidence: %+v", stats)
			}
		})
	}
}

func registerFixture(t *testing.T, f *resourceprobe.Fixture, identity string, rounds int) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"model": identity, "rounds": rounds})
	if err != nil {
		t.Fatal(err)
	}
	response := requestFixture(f, http.MethodPost, "/register", string(body), "")
	if response.Code != http.StatusOK {
		t.Fatalf("register: %s", response.Body.String())
	}
}

func requestFixture(f *resourceprobe.Fixture, method, path, body, auth string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", auth)
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	return w
}

func TestFixtureRejectsInvalidRequestsAndRetainsFailure(t *testing.T) {
	valid := `{"model":"probe-negative","instructions":"Resource probe for probe-negative","tools":[{"type":"function","name":"bench_echo"}],"input":[{"role":"user","content":"probe round 0"}]}`
	for _, tc := range []struct{ name, method, path, body, auth string }{
		{"method", http.MethodGet, "/v1/responses", valid, "Bearer test-key"},
		{"endpoint", http.MethodPost, "/wrong", valid, "Bearer test-key"},
		{"auth", http.MethodPost, "/v1/responses", valid, ""},
		{"JSON", http.MethodPost, "/v1/responses", "{", "Bearer test-key"},
		{"trailing JSON", http.MethodPost, "/v1/responses", valid + `{}`, "Bearer test-key"},
		{"identity", http.MethodPost, "/v1/responses", strings.ReplaceAll(valid, "probe-negative", "wrong"), "Bearer test-key"},
		{"round", http.MethodPost, "/v1/responses", strings.ReplaceAll(valid, "round 0", "round 1"), "Bearer test-key"},
		{"guidance", http.MethodPost, "/v1/responses", strings.ReplaceAll(valid, "Resource probe for", "Wrong guidance for"), "Bearer test-key"},
		{"tool catalog", http.MethodPost, "/v1/responses", strings.ReplaceAll(valid, "bench_echo", "wrong_tool"), "Bearer test-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := resourceprobe.NewFixture()
			registerFixture(t, fixture, "probe-negative", 1)
			w := requestFixture(fixture, tc.method, tc.path, tc.body, tc.auth)
			if w.Code < 400 || len(fixture.Snapshot(true).Errors) == 0 {
				t.Fatalf("bad request was accepted: status=%d body=%s", w.Code, w.Body.String())
			}
			stats := fixture.Snapshot(false)
			stats.Errors[0] = "caller overwrite"
			if fixture.Snapshot(false).Errors[0] == "caller overwrite" {
				t.Fatal("caller mutated retained fixture error")
			}
		})
	}
}

func TestFixtureRejectsChangedOpaqueReplayAndRepeatedRequests(t *testing.T) {
	initial := `{"model":"probe-negative","instructions":"Resource probe for probe-negative","tools":[{"type":"function","name":"bench_echo"}],"input":[{"role":"user","content":"probe round 0"}]}`
	for _, change := range []string{"signature", "large number", "tool arguments", "missing tool result", "repeat"} {
		t.Run(change, func(t *testing.T) {
			fixture := resourceprobe.NewFixture()
			registerFixture(t, fixture, "probe-negative", 1)
			first := requestFixture(fixture, http.MethodPost, "/v1/responses", initial, "Bearer test-key")
			if first.Code != http.StatusOK {
				t.Fatalf("initial: %s", first.Body.String())
			}
			if len(fixture.Snapshot(true).Errors) != 1 {
				t.Fatal("verification ignored outstanding tool result")
			}
			var response struct {
				Output []json.RawMessage `json:"output"`
			}
			if err := json.Unmarshal(first.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			input := []json.RawMessage{json.RawMessage(`{"role":"user","content":"probe round 0"}`)}
			input = append(input, response.Output...)
			prefix := "tool round 0:"
			envelope, _ := json.Marshal(map[string]any{"data": map[string]string{"text": prefix + strings.Repeat("x", 4096-len(prefix))}, "error": nil})
			result, _ := json.Marshal(map[string]string{"type": "function_call_output", "call_id": "probe-negative-call-0", "output": string(envelope)})
			input = append(input, result)
			switch change {
			case "signature":
				input[1] = bytes.Replace(input[1], []byte(strings.Repeat("s", 1024)), []byte(strings.Repeat("s", 1023)+"t"), 1)
			case "large number":
				input[1] = bytes.Replace(input[1], []byte("9007199254740993"), []byte("9007199254740992"), 1)
			case "tool arguments":
				input[2] = bytes.Replace(input[2], []byte(`\"round\":0`), []byte(`\"round\":1`), 1)
			case "missing tool result":
				input = input[:len(input)-1]
			case "repeat":
				input = input[:1]
			}
			body, _ := json.Marshal(map[string]any{"model": "probe-negative", "instructions": "Resource probe for probe-negative", "tools": []any{map[string]any{"type": "function", "name": "bench_echo"}}, "input": input})
			w := requestFixture(fixture, http.MethodPost, "/v1/responses", string(body), "Bearer test-key")
			if w.Code < 400 || len(fixture.Snapshot(false).Errors) == 0 {
				t.Fatalf("changed/repeated request accepted: %s", w.Body.String())
			}
		})
	}
}

func TestFixtureObservationWaitHonorsCancellation(t *testing.T) {
	fixture := resourceprobe.NewFixture()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := fixture.WaitObservations(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("observation wait ignored cancellation: %v", err)
	}
}

type blockedResponseWriter struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (w *blockedResponseWriter) Write(body []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return w.ResponseRecorder.Write(body)
}

func TestFixtureDifferentAgentsRespondConcurrently(t *testing.T) {
	fixture := resourceprobe.NewFixture()
	for _, identity := range []string{"probe-first", "probe-second"} {
		registerFixture(t, fixture, identity, 1)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	request := func(identity string) *http.Request {
		body, _ := json.Marshal(map[string]any{
			"model": identity, "instructions": "Resource probe for " + identity,
			"tools": []any{map[string]string{"type": "function", "name": "bench_echo"}},
			"input": []any{map[string]string{"role": "user", "content": "probe round 0"}},
		})
		r := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body)).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer test-key")
		return r
	}
	release := make(chan struct{})
	firstDone, secondDone := make(chan struct{}), make(chan struct{})
	secondStarted := false
	first := &blockedResponseWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), release: release}
	go func() { fixture.ServeHTTP(first, request("probe-first")); close(firstDone) }()
	defer func() {
		close(release)
		<-firstDone
		if secondStarted {
			<-secondDone
		}
	}()
	select {
	case <-first.entered:
	case <-ctx.Done():
		t.Fatal("first response did not reach writer")
	}
	second := httptest.NewRecorder()
	secondStarted = true
	go func() { fixture.ServeHTTP(second, request("probe-second")); close(secondDone) }()
	select {
	case <-secondDone:
		if second.Code != http.StatusOK {
			t.Fatalf("second response: %s", second.Body.String())
		}
	case <-ctx.Done():
		t.Fatal("one blocked response serialized an unrelated agent")
	}
	stats := fixture.Snapshot(false)
	if stats.Requests != 2 || stats.ToolCalls != 2 || len(stats.Errors) != 0 {
		t.Fatalf("concurrent fixture evidence: %+v", stats)
	}
}
