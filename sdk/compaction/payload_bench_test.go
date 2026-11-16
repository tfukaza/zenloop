package compaction

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/credential"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type payloadSummary struct {
	native            bool
	calls, counts     int
	bytes, countBytes int64
	wire              *openai.Model
	wireCount         int64
	held              func()
}

func (*payloadSummary) ModelID() string { return "summary" }
func (m *payloadSummary) CountInputTokens(ctx context.Context, r model.Request) (model.TokenCount, error) {
	m.counts++
	if !m.native {
		return model.TokenCount{}, model.ErrTokenCountingUnsupported
	}
	count := (int64(r.PreparedSystemPrompt().Len()+r.Messages().At(0).PreparedText().Len()) + 1) / 2
	if m.wire != nil {
		m.wireCount = count
		return m.wire.CountInputTokens(ctx, r)
	}
	return model.TokenCount{Known: true, Tokens: count}, nil
}
func (m *payloadSummary) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	defer runtime.KeepAlive(r)
	if r.Messages().Len() != 1 || r.Messages().At(0).Role() != model.User || r.Tools().Len() != 0 {
		return model.Response{}, fmt.Errorf("unexpected summary request shape")
	}
	divisor := 4
	if m.native {
		divisor = 2
	}
	if (r.PreparedSystemPrompt().Len()+r.Messages().At(0).PreparedText().Len()+divisor-1)/divisor > 256<<10 {
		return model.Response{}, fmt.Errorf("summary input ceiling exceeded")
	}
	m.calls++
	if m.held != nil {
		m.held()
		m.held = nil
	}
	if m.wire != nil {
		return m.wire.Generate(ctx, r)
	}
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "checkpoint"}), StopReason: model.Complete}, nil
}

type payloadTransport func(*http.Request) (*http.Response, error)

func (f payloadTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func newPayloadProbe(native bool) (*payloadSummary, error) {
	m := &payloadSummary{native: native}
	transport := payloadTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if r.Method != http.MethodPost || r.URL.Host != "127.0.0.1" {
			return nil, fmt.Errorf("unexpected HTTP request")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if int64(len(body)) != r.ContentLength {
			return nil, fmt.Errorf("incorrect ContentLength")
		}
		var request struct {
			Instructions string
			Input        []struct{ Role, Content string }
		}
		if err = json.Unmarshal(body, &request); err != nil {
			return nil, err
		}
		if len(request.Input) != 1 || request.Input[0].Role != "user" || !strings.Contains(request.Instructions, "conversation checkpoint") {
			return nil, fmt.Errorf("incorrect summary wire request")
		}
		_, fragment, ok := strings.Cut(request.Input[0].Content, "(consecutive data; fragments may continue an exchange):\n")
		if !ok || fragment == "" || !utf8.ValidString(fragment) {
			return nil, fmt.Errorf("invalid summary wire fragment")
		}
		reply := `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"checkpoint"}]}]}`
		switch r.URL.Path {
		case "/v1/responses":
			m.bytes += int64(len(body))
		case "/v1/responses/input_tokens":
			m.countBytes += int64(len(body))
			reply = fmt.Sprintf(`{"input_tokens":%d}`, m.wireCount)
		default:
			return nil, fmt.Errorf("unexpected HTTP path")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(reply)), ContentLength: int64(len(reply)), Request: r}, nil
	})
	var err error
	m.wire, err = bindOpenAIModel(openai.ClientConfig{Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: "http://127.0.0.1/v1", Credential: credential.Config{Source: credential.None}}}, HTTPClient: &http.Client{Transport: transport}}, openai.ModelConfig{Model: "summary"})
	return m, err
}

type payloadPrimary struct{}

func (*payloadPrimary) ModelID() string { return "primary" }
func (*payloadPrimary) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
}
func (*payloadPrimary) CountInputTokens(_ context.Context, r model.Request) (model.TokenCount, error) {
	tokens := int64(500)
	if r.Messages().Len() > 4 {
		tokens = 2_000_000
	}
	return model.TokenCount{Known: true, Tokens: tokens}, nil
}
func payloadWindow(mib, rounds int) sdk.ContextWindow {
	entries := make([]sdk.ContextMessage, 0, rounds*3+2)
	const unit = "source\n\t\"中文\\end"
	for i := range rounds {
		id := fmt.Sprint(i)
		text := strings.Repeat(unit, mib*(1<<20)/rounds/len(unit))
		entries = append(entries,
			sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "question " + id})},
			sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: "echo", Arguments: []byte(`{}`)})}})},
			sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: id, Name: "echo", Data: tool.Text(text)})}})},
		)
	}
	entries = append(entries, sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "latest question"})}, sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "latest answer"})})
	return sdk.NewContextWindow(sdk.ContextWindowInput{Messages: entries})
}
func runPayloadCompaction(ctx context.Context, w sdk.ContextWindow, summary *payloadSummary) error {
	primary := &payloadPrimary{}
	policy, err := New(Config{InputWindowTokens: 1_000_000, TargetTokens: 100_000, KeepRecentMessages: 2, SummaryTokens: 1024, MaxSummaryCalls: 256, Model: summary, SummaryInputWindowTokens: 256 << 10, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		return err
	}
	s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: primary}, Callbacks: sdk.AgentCallbacks{ManageContext: policy.Compact}}, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer s.Close(context.Background())
	if err = s.EditContext(ctx, func(c sdk.ContextEditContext) error { return c.Editor.Replace(w) }); err != nil {
		return err
	}
	err = s.Start("continue")
	if err != nil {
		return err
	}
	if _, err = s.Wait(ctx); err != nil {
		return err
	}
	if err = s.WaitIdle(ctx); err != nil {
		return err
	}
	result := s.ContextWindow()
	if result.Len() != 4 || result.At(0).Message.Text() != "[Conversation checkpoint]\ncheckpoint" {
		return fmt.Errorf("unexpected compacted window: %d", result.Len())
	}
	return nil
}

// BenchmarkPayloadCompaction includes session setup, context insertion, complete
// compaction and cleanup; immutable source fixture construction is untimed.
func BenchmarkPayloadCompaction(b *testing.B) {
	for _, mib := range []int{4, 16} {
		for _, rounds := range []int{1, 16} {
			for _, native := range []bool{false, true} {
				var probe *payloadSummary
				b.Run(fmt.Sprintf("MiB=%d/rounds=%d/native=%t", mib, rounds, native), func(b *testing.B) {
					w := payloadWindow(mib, rounds)
					if probe == nil {
						var err error
						probe, err = newPayloadProbe(native)
						if err != nil {
							b.Fatal(err)
						}
						if err := runPayloadCompaction(b.Context(), w, probe); err != nil {
							b.Fatal(err)
						}
					}
					summary := &payloadSummary{native: native}
					b.ReportAllocs()
					for b.Loop() {
						if err := runPayloadCompaction(b.Context(), w, summary); err != nil {
							b.Fatal(err)
						}
					}
					b.ReportMetric(float64(probe.bytes), "summary-wire-B/op")
					b.ReportMetric(float64(probe.countBytes), "count-wire-B/op")
					b.ReportMetric(float64(probe.calls), "summary-calls/op")
					b.ReportMetric(float64(probe.counts), "count-calls/op")
				})
			}
		}
	}
}

// TestPayloadCompactionMemory reports post-GC live heap while the first summary
// request is held, with immutable source history retained in both checkpoints.
func TestPayloadCompactionMemory(t *testing.T) {
	value := os.Getenv("ZENLOOP_COMPACTION_MEMORY")
	if value == "" {
		t.Skip("opt-in memory observation")
	}
	mib, err := strconv.Atoi(value)
	if err != nil || mib < 1 {
		t.Fatal("positive MiB required")
	}
	w := payloadWindow(mib, 16)
	runtime.GC()
	runtime.GC()
	var before, held runtime.MemStats
	runtime.ReadMemStats(&before)
	summary := &payloadSummary{held: func() { runtime.GC(); runtime.GC(); runtime.ReadMemStats(&held) }}
	if err := runPayloadCompaction(t.Context(), w, summary); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(w)
	t.Logf("history_heap=%d held_heap=%d incremental_heap=%d", before.HeapAlloc, held.HeapAlloc, int64(held.HeapAlloc)-int64(before.HeapAlloc))
}
