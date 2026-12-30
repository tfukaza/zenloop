package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

const storageCompleteReply = `{"id":"response","status":"completed","output":[],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`

func storageSessionModel(tb testing.TB, client *http.Client) *openai.Model {
	tb.Helper()
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: testConnection(tb, "test-key"), BaseURL: "https://response.invalid/v1", HTTPClient: client}, openai.ModelConfig{Model: "configured"})
	if err != nil {
		tb.Fatal(err)
	}
	return m
}

func storageSessionReply(r *http.Request, body string) *http.Response {
	return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(body)))
}

func storageSessionHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func BenchmarkSharedStorageSession(b *testing.B) {
	dir := b.TempDir()
	text := strings.Repeat("source\n", 585)
	data := tool.Text(text)
	executable := tooltest.Fixture{Spec: tool.Definition{Name: "echo", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}, OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) { return data, nil }}
	calls := 0
	m := storageSessionModel(b, &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if r.URL.Path == "/v1/responses/input_tokens" {
			io.Copy(io.Discard, r.Body)
			return storageSessionReply(r, `{"input_tokens":1}`), nil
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
			return storageSessionReply(r, fmt.Sprintf(`{"id":"seed","status":"completed","output":[{"type":"function_call","call_id":"c%d","name":"echo","arguments":"{}","status":"completed"}]}`, calls)), nil
		}
		var envelope struct {
			Data struct {
				Text string `json:"text"`
			}
		}
		if last.Type != "function_call_output" || json.Unmarshal([]byte(last.Output), &envelope) != nil || envelope.Data.Text != text {
			return nil, fmt.Errorf("tool history lost")
		}
		return storageSessionReply(r, storageCompleteReply), nil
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

// BenchmarkSharedStorageSessionMemory includes the SDK's task, history and
// transcript owners while the real adapter's request is in flight. It reports
// two-GC live heap checkpoints above an empty session. Run one case per
// process with -benchtime 1x.
func BenchmarkSharedStorageSessionMemory(b *testing.B) {
	for _, name := range []string{"plain16MiB", "escaped4MiB"} {
		b.Run(name, func(b *testing.B) {
			var held, idle int64
			for b.Loop() {
				held, idle = sessionStorageHeap(b, name)
			}
			b.ReportMetric(float64(held), "held-B")
			b.ReportMetric(float64(idle), "idle-B")
		})
	}
}

func sessionStorageHeap(b *testing.B, name string) (held, idle int64) {
	ctx, cancel := context.WithTimeout(b.Context(), 15*time.Second)
	defer cancel()
	ready, release := make(chan struct{}), make(chan struct{})
	m := storageSessionModel(b, &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if strings.Contains(r.URL.Path, "input_tokens") {
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				return nil, err
			}
			return storageSessionReply(r, `{"input_tokens":1}`), nil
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
		return storageSessionReply(r, storageCompleteReply), nil
	})})
	s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{WorkingDir: b.TempDir(), QueueLimits: sdk.QueueLimits{MaxBytes: 32 << 20}})
	if err != nil {
		b.Fatal(err)
	}
	defer func() {
		cancel()
		if err := s.Close(context.Background()); err != nil {
			b.Error(err)
		}
	}()
	base := storageSessionHeap()
	var source string
	switch name {
	case "plain16MiB":
		source = strings.Repeat("x", 16<<20)
	case "escaped4MiB":
		const unit = "source\n\t\"code\\中文"
		source = strings.Repeat(unit, (4<<20)/len(unit))
	default:
		b.Fatal("unknown workload")
	}
	err = s.Start(source)
	if err != nil {
		b.Fatal(err)
	}
	source = ""
	select {
	case <-ready:
	case <-ctx.Done():
		b.Fatal(ctx.Err())
	}
	heldHeap := storageSessionHeap()
	close(release)
	if _, err = s.Wait(ctx); err != nil {
		b.Fatal(err)
	}
	if err = s.WaitIdle(ctx); err != nil {
		b.Fatal(err)
	}
	idleHeap := storageSessionHeap()
	runtime.KeepAlive(s)
	return int64(heldHeap) - int64(base), int64(idleHeap) - int64(base)
}
