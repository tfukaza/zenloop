package main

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
	"testing"
	"time"
)

func noPause(context.Context, time.Duration) error { return nil }

func TestPayloadBytes(t *testing.T) {
	userSeed := "BENCH-00000007 The quick brown fox reads deterministic text. "
	echoSeed := "ECHO-t3-c2 deterministic tool output payload. "
	for _, size := range []int{0, 1, 3, len(userSeed), 1024 * 1024} {
		for name, check := range map[string]struct{ got, seed string }{"user": {userPrompt(7, size), userSeed}, "echo": {echoPayload(size, "t3-c2"), echoSeed}} {
			if len(check.got) != size {
				t.Fatalf("%s size %d: %d", name, size, len(check.got))
			}
			for index, b := range []byte(check.got) {
				if b != check.seed[index%len(check.seed)] {
					t.Fatalf("%s incorrect byte at %d", name, index)
				}
			}
		}
	}
	if echoPayload(20, "t3-c2") == echoPayload(20, "t3-c3") {
		t.Fatal("nonce absent")
	}
}

func TestDriveRampAndCheckpointSchedule(t *testing.T) {
	var prompts []string
	var events []event
	s := scenario{Kind: "ramp", Targets: []int{3, 8}, Chunk: 4}
	err := drive(context.Background(), s, func(prompt string) error { prompts = append(prompts, prompt); return nil }, func(e event) error { events = append(events, e); return nil }, noPause)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(prompts, []string{"BEN", "BENC", "B"}) {
		t.Fatalf("prompts: %q", prompts)
	}
	expected := []event{{Phase: "initialized"}, {Phase: "turn", N: 1, Bytes: 3}, {Phase: "checkpoint", Bytes: 3}, {Phase: "turn", N: 2, Bytes: 7}, {Phase: "turn", N: 3, Bytes: 8}, {Phase: "checkpoint", Bytes: 8}, {Phase: "done"}}
	if !reflect.DeepEqual(events, expected) {
		t.Fatalf("events: %#v", events)
	}
	// Longer chunks make the offset encoded in the seed observable.
	prompts = nil
	err = drive(context.Background(), scenario{Kind: "ramp", Targets: []int{16, 40}, Chunk: 20}, func(prompt string) error { prompts = append(prompts, prompt); return nil }, func(event) error { return nil }, noPause)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(prompts[1], "BENCH-00000016") {
		t.Fatalf("wrong offset: %q", prompts[1])
	}
}

func TestDriveTurnsAndFailures(t *testing.T) {
	var events []event
	count := 0
	err := drive(context.Background(), scenario{Turns: 3, PromptBytes: 20, CheckpointEvery: 2}, func(prompt string) error {
		count++
		if !strings.HasPrefix(prompt, fmt.Sprintf("BENCH-%08d", count)) {
			t.Errorf("wrong prompt: %q", prompt)
		}
		return nil
	}, func(e event) error { events = append(events, e); return nil }, noPause)
	if err != nil {
		t.Fatal(err)
	}
	expected := []event{{Phase: "initialized"}, {Phase: "turn", N: 1}, {Phase: "turn", N: 2}, {Phase: "checkpoint", Turn: 2}, {Phase: "turn", N: 3}, {Phase: "done"}}
	if !reflect.DeepEqual(events, expected) {
		t.Fatalf("events: %#v", events)
	}
	events = nil
	failure := errors.New("send failed")
	err = drive(context.Background(), scenario{Turns: 2, CheckpointEvery: 1}, func(string) error { return failure }, func(e event) error { events = append(events, e); return nil }, noPause)
	if !errors.Is(err, failure) || !reflect.DeepEqual(events, []event{{Phase: "initialized"}}) {
		t.Fatalf("failure: %v %#v", err, events)
	}
}

func TestStartupAndIdleDoNotSend(t *testing.T) {
	for _, kind := range []string{"startup", "idle"} {
		var sleeps []time.Duration
		if err := drive(context.Background(), scenario{Kind: kind}, func(string) error { t.Fatal("unexpected send"); return nil }, func(event) error { return nil }, func(_ context.Context, d time.Duration) error { sleeps = append(sleeps, d); return nil }); err != nil {
			t.Fatal(err)
		}
		duration := time.Second
		if kind == "idle" {
			duration = time.Minute
		}
		if !reflect.DeepEqual(sleeps, []time.Duration{time.Second, duration}) {
			t.Fatalf("%s durations: %v", kind, sleeps)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := pause(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("pause cancellation: %v", err)
	}
}

func TestPublicSessionToolRoundsAndHistory(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var request struct {
			Store bool `json:"store"`
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
			Input []struct {
				Role    string          `json:"role"`
				Type    string          `json:"type"`
				Content json.RawMessage `json:"content"`
				CallID  string          `json:"call_id"`
				Output  string          `json:"output"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode: %v", err)
			http.Error(w, "bad", 400)
			return
		}
		if r.URL.Path != "/v1/responses" || request.Store || len(request.Tools) != 1 || request.Tools[0].Name != "bench_echo" {
			t.Errorf("unexpected request: %s %#v", r.URL.Path, request)
		}
		var users []string
		for _, message := range request.Input {
			if message.Role == "user" {
				var text string
				if err := json.Unmarshal(message.Content, &text); err != nil {
					t.Errorf("user content: %s", message.Content)
				}
				users = append(users, text)
			}
		}
		expectedUsers := []string{userPrompt(1, 64)}
		if calls >= 3 {
			expectedUsers = append(expectedUsers, userPrompt(2, 64))
		}
		if !reflect.DeepEqual(users, expectedUsers) {
			t.Errorf("users: %q", users)
		}
		if calls%2 == 0 {
			callID := fmt.Sprintf("call_%d", calls/2)
			found := false
			for _, message := range request.Input {
				if message.Type == "function_call_output" && message.CallID == callID {
					found = true
					var envelope struct {
						CallID string `json:"call_id"`
						Data   struct {
							Text string `json:"text"`
						} `json:"data"`
						Error any `json:"error"`
					}
					if err := json.Unmarshal([]byte(message.Output), &envelope); err != nil || !strings.HasPrefix(envelope.CallID, "bench_echo-") || envelope.Data.Text != "ECHO-t1-c0 deterministic tool output payload. ECHO-t1-c0 deterministic " || envelope.Error != nil {
						t.Errorf("echo result: %q", message.Output)
					}
				}
			}
			if !found {
				t.Errorf("missing result %s", callID)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if calls%2 == 1 {
			turn := (calls + 1) / 2
			fmt.Fprintf(w, `{"id":"r%d","status":"completed","output":[{"type":"function_call","id":"fc%d","status":"completed","call_id":"call_%d","name":"bench_echo","arguments":"{\"size\":71,\"nonce\":\"t1-c0\"}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`, calls, turn, turn)
		} else {
			fmt.Fprintf(w, `{"id":"r%d","status":"completed","output":[{"type":"message","id":"msg%d","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`, calls, calls)
		}
	}))
	defer server.Close()
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := run(ctx, server.URL, scenario{Turns: 2, PromptBytes: 64}, &out, noPause); err != nil {
		t.Fatal(err)
	}
	if calls != 4 {
		t.Fatalf("calls: %d", calls)
	}
	var phases []string
	decoder := json.NewDecoder(&out)
	for decoder.More() {
		var e event
		if err := decoder.Decode(&e); err != nil {
			t.Fatal(err)
		}
		phases = append(phases, e.Phase)
	}
	if !reflect.DeepEqual(phases, []string{"runtime", "initialized", "turn", "turn", "done"}) {
		t.Fatalf("phases: %v", phases)
	}
}
