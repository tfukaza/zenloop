package openai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func storageRequest(name string) (model.Request, string) {
	var input model.RequestInput
	var source string
	switch name {
	case "plain16MiB":
		source = strings.Repeat("x", 16<<20)
	case "escaped4MiB":
		source = strings.Repeat("source\n\t\"code\\中文", (4<<20)/len("source\n\t\"code\\中文"))
	case "tools50", "tools500":
		count := 50
		if name == "tools500" {
			count = 500
		}
		for i := range count {
			id := fmt.Sprint(i)
			input.Messages = append(input.Messages, model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: "echo", Arguments: json.RawMessage(`{}`)})}}), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: id, Name: "echo", Data: tool.Text(strings.Repeat("source\n", 585))})}}))
		}
		source = "finish"
	default:
		panic("unknown storage workload")
	}
	input.Messages = append(input.Messages, model.NewMessage(model.MessageInput{Role: model.User, Text: source}))
	return model.NewRequest(input), source
}

var storageAdmissionSink model.Message

func BenchmarkSharedStorageAdmission(b *testing.B) {
	for _, name := range []string{"plain16MiB", "escaped4MiB"} {
		b.Run(name, func(b *testing.B) {
			source := strings.Repeat("x", 16<<20)
			if name == "escaped4MiB" {
				const unit = "source\n\t\"code\\中文"
				source = strings.Repeat(unit, (4<<20)/len(unit))
			}
			input := model.MessageInput{Role: model.User, Text: source}
			if got := model.NewMessage(input).Text(); got != source {
				b.Fatal("message text changed")
			}
			defer func() { storageAdmissionSink = model.Message{} }()
			b.ReportAllocs()
			for b.Loop() {
				storageAdmissionSink = model.NewMessage(input)
			}
		})
	}
}

func BenchmarkSharedStorageGenerate(b *testing.B) {
	for _, name := range []string{"plain16MiB", "escaped4MiB", "tools50", "tools500"} {
		b.Run(name, func(b *testing.B) {
			validate := true
			req, source := storageRequest(name)
			m := newResponseModel(b, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if validate {
					raw, err := io.ReadAll(r.Body)
					if err != nil {
						return nil, err
					}
					if int64(len(raw)) != r.ContentLength {
						return nil, fmt.Errorf("length mismatch")
					}
					var wire struct {
						Input []struct {
							Content string `json:"content"`
							Output  string `json:"output"`
						}
					}
					if err = json.Unmarshal(raw, &wire); err != nil {
						return nil, err
					}
					if len(wire.Input) == 0 || wire.Input[len(wire.Input)-1].Content != source {
						return nil, fmt.Errorf("wrong history")
					}
					if strings.HasPrefix(name, "tools") {
						var envelope struct {
							Data struct {
								Text string `json:"text"`
							}
						}
						if err = json.Unmarshal([]byte(wire.Input[1].Output), &envelope); err != nil || envelope.Data.Text != strings.Repeat("source\n", 585) {
							return nil, fmt.Errorf("wrong tool envelope: %v", err)
						}
					}
				} else if _, err := io.Copy(io.Discard, struct{ io.Reader }{r.Body}); err != nil {
					return nil, err
				}
				return requestReply(r, 200, completeReply), nil
			})})
			if _, err := m.Generate(b.Context(), req); err != nil {
				b.Fatal(err)
			}
			validate = false
			source = ""
			b.ReportAllocs()
			for b.Loop() {
				if _, err := m.Generate(b.Context(), req); err != nil {
					b.Fatal(err)
				}
			}
			runtime.KeepAlive(req)
		})
	}
}

func storageHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// TestSharedStorageLiveMemory pauses the real adapter after HTTP body construction.
// Run each workload in a fresh process; these are live checkpoints, not peak RSS.
func TestSharedStorageLiveMemory(t *testing.T) {
	name := os.Getenv("ZENLOOP_STORAGE_MEMORY")
	if name == "" {
		t.Skip("set ZENLOOP_STORAGE_MEMORY to a benchmark workload")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ready, release := make(chan struct{}), make(chan struct{})
	m := newResponseModel(t, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		close(ready)
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		if _, err := io.Copy(io.Discard, struct{ io.Reader }{r.Body}); err != nil {
			return nil, err
		}
		return requestReply(r, 200, completeReply), nil
	})})
	base := storageHeap()
	req, source := storageRequest(name)
	if os.Getenv("ZENLOOP_STORAGE_RETAIN_SOURCE") != "1" {
		source = ""
	}
	history := storageHeap()
	done := make(chan error, 1)
	go func() { _, err := m.Generate(ctx, req); done <- err }()
	joined := false
	defer func() {
		cancel()
		if joined {
			return
		}
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("generation did not stop")
		}
	}()
	select {
	case <-ready:
	case err := <-done:
		joined = true
		t.Fatalf("generation failed before request: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	held := storageHeap()
	close(release)
	select {
	case err := <-done:
		joined = true
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	runtime.KeepAlive(req)
	runtime.KeepAlive(source)
	runtime.KeepAlive(m)
	t.Logf("workload=%s retainedSource=%t history=%d held=%d requestIncrement=%d bytes above baseline; two-GC live checkpoints", name, source != "", int64(history)-int64(base), int64(held)-int64(base), int64(held)-int64(history))
}

func BenchmarkSharedStorageSession(b *testing.B) {
	dir := b.TempDir()
	text := strings.Repeat("source\n", 585)
	data := tool.Text(text)
	executable := tooltest.Fixture{Spec: tool.Definition{Name: "echo", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}, OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return data, nil }}
	calls := 0
	m := newResponseModel(b, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if r.URL.Path == "/v1/responses/input_tokens" {
			io.Copy(io.Discard, r.Body)
			return requestReply(r, 200, `{"input_tokens":1}`), nil
		}
		var wire struct {
			Input []struct {
				Type    string `json:"type"`
				Content string `json:"content"`
				Output  string `json:"output"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			return nil, err
		}
		if len(wire.Input) == 0 {
			return nil, fmt.Errorf("empty history")
		}
		last := wire.Input[len(wire.Input)-1]
		calls++
		if calls%2 == 1 {
			if last.Content != text {
				return nil, fmt.Errorf("expected next user turn")
			}
			if calls > 1 && len(wire.Input) < 4 {
				return nil, fmt.Errorf("history lost")
			}
			return requestReply(r, 200, fmt.Sprintf(`{"id":"seed","status":"completed","output":[{"type":"function_call","call_id":"c%d","name":"echo","arguments":"{}","status":"completed"}]}`, calls)), nil
		}
		var envelope struct {
			Data struct {
				Text string `json:"text"`
			}
		}
		if last.Type != "function_call_output" || json.Unmarshal([]byte(last.Output), &envelope) != nil || envelope.Data.Text != text {
			return nil, fmt.Errorf("tool history lost")
		}
		return requestReply(r, 200, completeReply), nil
	})})
	b.ReportAllocs()
	for b.Loop() {
		calls = 0
		s, err := sdk.NewSession(b.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{executable}}, sdk.SessionConfig{WorkingDir: dir})
		if err != nil {
			b.Fatal(err)
		}
		for range 25 {
			err = s.Start(text)
			if err != nil {
				s.Close(context.Background())
				b.Fatal(err)
			}
			if _, err = s.Wait(b.Context()); err != nil {
				s.Close(context.Background())
				b.Fatal(err)
			}
			if err = s.WaitIdle(b.Context()); err != nil {
				s.Close(context.Background())
				b.Fatal(err)
			}
		}
		if err = s.Close(context.Background()); err != nil {
			b.Fatal(err)
		}
		if calls != 50 {
			b.Fatalf("model calls: %d", calls)
		}
	}
}

// TestSharedStorageSessionMemory includes the SDK's task, history and transcript
// owners while the real adapter's request is in flight.
func TestSharedStorageSessionMemory(t *testing.T) {
	name := os.Getenv("ZENLOOP_STORAGE_SESSION_MEMORY")
	if name == "" {
		t.Skip("set ZENLOOP_STORAGE_SESSION_MEMORY=plain16MiB or escaped4MiB")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ready, release := make(chan struct{}), make(chan struct{})
	m := newResponseModel(t, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if strings.Contains(r.URL.Path, "input_tokens") {
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				return nil, err
			}
			return requestReply(r, 200, `{"input_tokens":1}`), nil
		}
		close(ready)
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		if _, err := io.Copy(io.Discard, struct{ io.Reader }{r.Body}); err != nil {
			return nil, err
		}
		return requestReply(r, 200, completeReply), nil
	})})
	s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{WorkingDir: t.TempDir(), QueueLimits: sdk.QueueLimits{MaxBytes: 32 << 20}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	base := storageHeap()
	var source string
	switch name {
	case "plain16MiB":
		source = strings.Repeat("x", 16<<20)
	case "escaped4MiB":
		const unit = "source\n\t\"code\\中文"
		source = strings.Repeat(unit, (4<<20)/len(unit))
	default:
		t.Fatal("unknown workload")
	}
	err = s.Start(source)
	if err != nil {
		t.Fatal(err)
	}
	source = ""
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	held := storageHeap()
	close(release)
	if _, err = s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	idle := storageHeap()
	runtime.KeepAlive(s)
	t.Logf("workload=%s heldSDK=%d idleSDK=%d bytes above empty-session baseline; two-GC live checkpoints", name, int64(held)-int64(base), int64(idle)-int64(base))
}
