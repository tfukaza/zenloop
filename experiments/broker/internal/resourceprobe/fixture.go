package resourceprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Observation records the first provider request that contains a delivered message.
type Observation struct {
	Model     string `json:"model"`
	Batch     string `json:"batch"`
	Sequence  int    `json:"sequence"`
	SentNS    int64  `json:"sent_ns"`
	SeenNS    int64  `json:"seen_ns"`
	MessageID string `json:"message_id"`
	From      string `json:"from"`
	Queue     string `json:"queue"`
	Bytes     int    `json:"bytes"`
}

// FixtureStats exposes correctness and latency evidence, independently of client memory.
type FixtureStats struct {
	ModelRequests     map[string]uint64      `json:"model_requests"`
	Traffic           HTTPTraffic            `json:"traffic"`
	ByEndpoint        map[string]BodyTraffic `json:"by_endpoint"`
	Connections       uint64                 `json:"connections"`
	ActiveConnections int                    `json:"active_connections"`
	Requests          int                    `json:"requests"`
	ToolCalls         int                    `json:"tool_calls"`
	Completions       int                    `json:"completions"`
	Models            int                    `json:"models"`
	Errors            []string               `json:"errors"`
	Observations      []Observation          `json:"observations"`
}

type script struct {
	mu                     sync.Mutex
	input                  []any
	native                 []any
	rounds                 int
	results                int
	pending                bool
	users                  int
	seen                   map[string]bool
	limit                  int
	toolBytes, replayBytes int
}

// Fixture validates append-only native histories and emits deterministic responses.
// Errors remain sticky so a worker cannot turn rejected requests into a valid trial.
type Fixture struct {
	mu      sync.Mutex
	agents  map[string]*script
	stats   FixtureStats
	changed chan struct{}
}

// NewFixture returns an isolated HTTP fixture. No vendor traffic is performed.
func NewFixture() *Fixture {
	return &Fixture{agents: make(map[string]*script), changed: make(chan struct{}), stats: FixtureStats{ByEndpoint: make(map[string]BodyTraffic), ModelRequests: make(map[string]uint64)}}
}

// WaitObservations blocks on arrivals rather than polling agent or queue state.
func (f *Fixture) WaitObservations(ctx context.Context, count int) error {
	for {
		f.mu.Lock()
		if len(f.stats.Errors) > 0 {
			err := fmt.Errorf("fixture failed: %s", f.stats.Errors[0])
			f.mu.Unlock()
			return err
		}
		if len(f.stats.Observations) >= count {
			f.mu.Unlock()
			return nil
		}
		changed := f.changed
		f.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Snapshot returns an owned result. Verify additionally rejects outstanding tool results.
func (f *Fixture) Snapshot(verify bool) FixtureStats {
	f.mu.Lock()
	s := f.stats
	s.ModelRequests = make(map[string]uint64, len(f.stats.ModelRequests))
	for k, v := range f.stats.ModelRequests {
		s.ModelRequests[k] = v
	}
	s.ByEndpoint = make(map[string]BodyTraffic, len(f.stats.ByEndpoint))
	for k, v := range f.stats.ByEndpoint {
		s.ByEndpoint[k] = v
	}
	s.Models = len(f.agents)
	s.Errors = append([]string{}, s.Errors...)
	s.Observations = append([]Observation{}, s.Observations...)
	agents := make(map[string]*script, len(f.agents))
	if verify {
		for identity, a := range f.agents {
			agents[identity] = a
		}
	}
	f.mu.Unlock()
	if verify {
		for identity, a := range agents {
			a.mu.Lock()
			if a.pending {
				s.Errors = append(s.Errors, identity+": outstanding tool result")
			}
			a.mu.Unlock()
		}
	}
	return s
}

// ServeHTTP serves native generation endpoints plus /stats and /verify.
func (f *Fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var received uint64
	r.Body = countedBody{r.Body, func(n int) { received += uint64(n) }}
	writer := &fixtureWriter{ResponseWriter: w}
	w = writer
	defer func() {
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		v := &f.stats.Traffic.Provider
		if controlPath(r.URL.Path) {
			v = &f.stats.Traffic.Control
		}
		endpoint := r.Method + " " + r.URL.Path
		e := f.stats.ByEndpoint[endpoint]
		for _, counter := range []*BodyTraffic{v, &e} {
			counter.Requests++
			counter.RequestBytes += received
			counter.ResponseBytes += writer.bytes
			if writer.status >= 400 {
				counter.Failures++
			}
		}
		f.stats.ByEndpoint[endpoint] = e
	}()

	if r.URL.Path == "/wait-observations" {
		count, err := strconv.Atoi(r.URL.Query().Get("count"))
		if err != nil || count < 0 || count > 200000 {
			http.Error(w, "invalid observation count", 400)
			return
		}
		if err = f.WaitObservations(r.Context(), count); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f.Snapshot(false))
		return
	}
	if r.URL.Path == "/register" {
		var value struct {
			Model       string `json:"model"`
			Rounds      int    `json:"rounds"`
			ToolBytes   int    `json:"tool_bytes"`
			ReplayBytes int    `json:"replay_bytes"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&value) != nil || !strings.HasPrefix(value.Model, "probe-") || value.Rounds < 1 || value.Rounds > 256 {
			http.Error(w, "invalid registration", 400)
			return
		}
		if value.ToolBytes == 0 {
			value.ToolBytes = 4096
		}
		if value.ReplayBytes == 0 {
			value.ReplayBytes = 1024
		}
		if (value.ToolBytes != 4096 && value.ToolBytes != 65536) || value.ReplayBytes < 0 || value.ReplayBytes > 65536 {
			http.Error(w, "invalid payload size", 400)
			return
		}
		f.mu.Lock()
		a := f.agents[value.Model]
		if a == nil {
			a = &script{seen: make(map[string]bool)}
			f.agents[value.Model] = a
		}
		f.mu.Unlock()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.rounds > 0 {
			http.Error(w, "script already started", 400)
			return
		}
		a.limit = value.Rounds
		a.toolBytes, a.replayBytes = value.ToolBytes, value.ReplayBytes
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.URL.Path == "/stats" || r.URL.Path == "/verify" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f.Snapshot(r.URL.Path == "/verify"))
		return
	}
	f.mu.Lock()
	f.stats.Requests++
	f.mu.Unlock()
	if err := f.generate(w, r); err != nil {
		f.mu.Lock()
		f.stats.Errors = append(f.stats.Errors, err.Error())
		close(f.changed)
		f.changed = make(chan struct{})
		f.mu.Unlock()
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func (f *Fixture) generate(w http.ResponseWriter, r *http.Request) error {
	provider := map[string]string{"/v1/responses": "openai", "/v1/messages": "anthropic", "/v1beta/interactions": "google", "/v1/chat/completions": "inception"}[r.URL.Path]
	if provider == "" || r.Method != http.MethodPost {
		return fmt.Errorf("unexpected endpoint %s %s", r.Method, r.URL.Path)
	}
	if provider == "google" {
		if r.Header.Get("X-Goog-Api-Key") != "test-key" {
			return fmt.Errorf("missing synthetic Gemini key")
		}
	} else if r.Header.Get("Authorization") != "Bearer test-key" {
		return fmt.Errorf("missing synthetic authorization")
	}
	var body map[string]any
	d := json.NewDecoder(io.LimitReader(r.Body, 64<<20))
	d.UseNumber()
	if err := d.Decode(&body); err != nil {
		return fmt.Errorf("request JSON: %w", err)
	}
	var trailing any
	if err := d.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("trailing request JSON")
	}
	identity, _ := body["model"].(string)
	if !strings.HasPrefix(identity, "probe-") {
		return fmt.Errorf("invalid probe identity %q", identity)
	}
	field := "input"
	if provider == "anthropic" || provider == "inception" {
		field = "messages"
	}
	input, ok := body[field].([]any)
	if !ok {
		return fmt.Errorf("missing native input")
	}
	system := stringValue(body["instructions"])
	if provider == "anthropic" {
		system = contentText(body["system"])
	}
	if provider == "google" {
		system = stringValue(body["system_instruction"])
	}
	if provider == "inception" && len(input) > 0 {
		first, _ := input[0].(map[string]any)
		if first["role"] == "system" {
			system = stringValue(first["content"])
			input = input[1:]
		}
	}
	if !strings.Contains(system, "Resource probe for "+identity) {
		return fmt.Errorf("%s: missing system identity", identity)
	}
	tools, ok := body["tools"].([]any)
	if !ok || len(tools) != 1 {
		return fmt.Errorf("%s: expected bench_echo tool declaration", identity)
	}
	declaration, _ := tools[0].(map[string]any)
	if provider == "inception" {
		declaration, _ = declaration["function"].(map[string]any)
	}
	if declaration["name"] != "bench_echo" {
		return fmt.Errorf("%s: unexpected tool declaration", identity)
	}
	f.mu.Lock()
	a := f.agents[identity]
	if a != nil {
		f.stats.ModelRequests[identity]++
	}
	f.mu.Unlock()
	if a == nil {
		return fmt.Errorf("unknown probe identity %q", identity)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(input) <= len(a.input) || (len(a.input) > 0 && !reflect.DeepEqual(a.input, input[:len(a.input)])) {
		return fmt.Errorf("%s: native history was changed, truncated or repeated", identity)
	}
	native := collectNative(input)
	if !reflect.DeepEqual(native, a.native) {
		return fmt.Errorf("%s: native reasoning/replay changed", identity)
	}
	users, results, err := inspectInput(provider, input)
	if err != nil {
		return fmt.Errorf("%s: %w", identity, err)
	}
	if len(users) < a.users || len(results) < a.results {
		return fmt.Errorf("%s: missing prior user/tool results", identity)
	}
	for i, result := range results {
		if result.id != fmt.Sprintf("%s-call-%d", identity, i) {
			return fmt.Errorf("%s: unexpected result id %s", identity, result.id)
		}
		var envelope struct {
			Data struct {
				Text string `json:"text"`
			} `json:"data"`
			Error any `json:"error"`
		}
		if err := json.Unmarshal([]byte(result.text), &envelope); err != nil || envelope.Error != nil || envelope.Data.Text != toolPayload(i, a.toolBytes) {
			return fmt.Errorf("%s: corrupt tool result %d", identity, i)
		}
	}
	newUsers := users[a.users:]
	newRound := -1
	for _, text := range newUsers {
		if strings.HasPrefix(text, "probe round ") {
			n, err := strconv.Atoi(strings.TrimPrefix(text, "probe round "))
			if err != nil || n != a.rounds || n >= a.limit || newRound != -1 || a.pending {
				return fmt.Errorf("%s: invalid round %q", identity, text)
			}
			newRound = n
		} else if !strings.HasPrefix(text, "[Message ") {
			return fmt.Errorf("%s: unexpected user input", identity)
		}
		if err := f.observe(identity, a, text); err != nil {
			return err
		}
	}
	if a.pending {
		if len(results) != a.results+1 {
			return fmt.Errorf("%s: missing pending tool result", identity)
		}
		a.pending = false
	} else if len(results) != a.results {
		return fmt.Errorf("%s: unsolicited tool result", identity)
	}
	if newRound < 0 && len(newUsers) == 0 && len(results) == a.results {
		return fmt.Errorf("%s: extra request without new input", identity)
	}
	a.input = input
	a.results = len(results)
	a.users = len(users)
	var response map[string]any
	if newRound >= 0 {
		response, a.native = toolResponse(provider, identity, newRound, a.replayBytes, a.native)
		a.rounds++
		a.pending = true
		f.mu.Lock()
		f.stats.ToolCalls++
		f.mu.Unlock()
	} else {
		response = completion(provider, fmt.Sprintf("done %d", a.rounds-1))
		f.mu.Lock()
		f.stats.Completions++
		f.mu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(response)
}

func collectNative(value any) []any {
	var found []any
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, y := range x {
				walk(y)
			}
		case map[string]any:
			if _, ok := x["probe_blob"]; ok {
				found = append(found, x)
				return
			}
			for _, key := range []string{"content", "messages", "input", "output", "steps", "choices", "message"} {
				if y, ok := x[key]; ok {
					walk(y)
				}
			}
		}
	}
	walk(value)
	return found
}

type resultInput struct{ id, text string }

func inspectInput(provider string, input []any) ([]string, []resultInput, error) {
	var users []string
	var results []resultInput
	for _, v := range input {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("invalid input entry")
		}
		typeName, _ := m["type"].(string)
		role, _ := m["role"].(string)
		switch provider {
		case "openai":
			if role == "user" {
				s, ok := m["content"].(string)
				if !ok {
					return nil, nil, fmt.Errorf("invalid user content")
				}
				users = append(users, s)
			}
			if typeName == "function_call_output" {
				results = append(results, resultInput{stringValue(m["call_id"]), stringValue(m["output"])})
			}
		case "inception":
			if role == "user" {
				users = append(users, stringValue(m["content"]))
			}
			if role == "tool" {
				results = append(results, resultInput{stringValue(m["tool_call_id"]), stringValue(m["content"])})
			}
		case "anthropic":
			if role != "user" {
				continue
			}
			blocks, _ := m["content"].([]any)
			for _, b := range blocks {
				x, _ := b.(map[string]any)
				if x["type"] == "text" {
					users = append(users, stringValue(x["text"]))
				}
				if x["type"] == "tool_result" {
					results = append(results, resultInput{stringValue(x["tool_use_id"]), contentText(x["content"])})
				}
			}
		case "google":
			if typeName == "user_input" {
				users = append(users, contentText(m["content"]))
			}
			if typeName == "function_result" {
				results = append(results, resultInput{stringValue(m["call_id"]), contentText(m["result"])})
			}
		}
	}
	return users, results, nil
}
func stringValue(v any) string { s, _ := v.(string); return s }
func contentText(v any) string {
	var b strings.Builder
	xs, _ := v.([]any)
	for _, x := range xs {
		m, _ := x.(map[string]any)
		b.WriteString(stringValue(m["text"]))
	}
	return b.String()
}

func (f *Fixture) observe(identity string, a *script, text string) error {
	var messageID, from, queue string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "[Message ") {
			fields := strings.Fields(line)
			if len(fields) != 6 || fields[2] != "from" || fields[4] != "to" {
				return fmt.Errorf("invalid message header")
			}
			messageID = fields[1]
			from = fields[3]
			queue = strings.TrimSuffix(fields[5], "]")
		}
		if !strings.HasPrefix(line, "probe-msg|") {
			continue
		}
		parts := strings.SplitN(line, "|", 5)
		if len(parts) != 5 || messageID == "" || from == "" || queue == "" {
			return fmt.Errorf("invalid delivery body/header")
		}
		if strings.Trim(parts[4], "x") != "" {
			return fmt.Errorf("corrupt delivery padding")
		}
		key := parts[1] + "|" + parts[2]
		if a.seen[key] {
			return fmt.Errorf("%s: duplicate delivery %s", identity, key)
		}
		a.seen[key] = true
		n, _ := strconv.Atoi(parts[2])
		sent, _ := strconv.ParseInt(parts[3], 10, 64)
		f.mu.Lock()
		f.stats.Observations = append(f.stats.Observations, Observation{Model: identity, Batch: parts[1], Sequence: n, SentNS: sent, SeenNS: time.Now().UnixNano(), MessageID: messageID, From: from, Queue: queue, Bytes: len(line)})
		close(f.changed)
		f.changed = make(chan struct{})
		f.mu.Unlock()
	}
	return nil
}

// ToolPayload is exactly 4096 deterministic bytes, with a distinct round prefix.
func ToolPayload(round int) string {
	return toolPayload(round, 4096)
}
func toolPayload(round, size int) string {
	prefix := fmt.Sprintf("tool round %d:", round)
	return prefix + strings.Repeat("x", size-len(prefix))
}

func toolResponse(provider, identity string, round, replayBytes int, prior []any) (map[string]any, []any) {
	id := fmt.Sprintf("%s-call-%d", identity, round)
	args := map[string]any{"round": round}
	argbytes, _ := json.Marshal(args)
	blob := strings.Repeat("s", replayBytes)
	future := map[string]any{"number": json.Number("9007199254740993"), "nested": []any{"preserved", json.Number("7")}}
	var native any
	var response map[string]any
	switch provider {
	case "openai":
		native = map[string]any{"type": "reasoning", "id": "reason-" + id, "summary": []any{}, "encrypted_content": blob, "probe_blob": true, "future": future}
		response = map[string]any{"id": id, "status": "completed", "output": []any{native, map[string]any{"probe_blob": true, "type": "function_call", "id": id, "call_id": id, "name": "bench_echo", "arguments": string(argbytes), "status": "completed"}}}
	case "anthropic":
		native = map[string]any{"type": "thinking", "thinking": "debug", "signature": blob, "probe_blob": true, "future": future}
		response = map[string]any{"id": id, "type": "message", "role": "assistant", "stop_reason": "tool_use", "content": []any{native, map[string]any{"probe_blob": true, "type": "tool_use", "id": id, "name": "bench_echo", "input": args}}}
	case "google":
		native = map[string]any{"type": "thought", "signature": blob, "summary": []any{}, "probe_blob": true, "future": future}
		response = map[string]any{"id": id, "status": "requires_action", "steps": []any{native, map[string]any{"probe_blob": true, "type": "function_call", "id": id, "name": "bench_echo", "arguments": args}}}
	case "inception":
		native = map[string]any{"role": "assistant", "content": nil, "probe_blob": blob, "future": future, "tool_calls": []any{map[string]any{"id": id, "type": "function", "function": map[string]any{"name": "bench_echo", "arguments": string(argbytes)}}}}
		response = map[string]any{"id": id, "choices": []any{map[string]any{"index": 0, "finish_reason": "tool_calls", "message": native}}}
	}
	// Normalize numbers exactly as the request decoder does, independently of adapters.
	b, _ := json.Marshal(response)
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	var normalized any
	_ = decoder.Decode(&normalized)
	return response, append(prior, collectNative(normalized)...)
}

func completion(provider, text string) map[string]any {
	switch provider {
	case "openai":
		return map[string]any{"id": "final", "status": "completed", "output": []any{map[string]any{"type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": text}}}}}
	case "anthropic":
		return map[string]any{"id": "final", "type": "message", "role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": text}}}
	case "google":
		return map[string]any{"id": "final", "status": "completed", "steps": []any{map[string]any{"type": "model_output", "content": []any{map[string]any{"type": "text", "text": text}}}}}
	default:
		return map[string]any{"id": "final", "choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": text}}}}
	}
}
