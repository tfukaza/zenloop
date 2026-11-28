package resourceprobe

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// Ledger counts logical payload bytes once, not their physical heap representations.
// ReplayBlobBytes describes fixture-generated opaque blobs, not native JSON size.
type Ledger struct {
	ContextChecks      uint64 `json:"context_checks"`
	Rounds             uint64 `json:"rounds"`
	ModelCalls         uint64 `json:"model_calls"`
	ToolCalls          uint64 `json:"tool_calls"`
	PromptBytes        uint64 `json:"prompt_bytes"`
	ToolArgumentBytes  uint64 `json:"tool_argument_bytes"`
	ToolTextBytes      uint64 `json:"tool_text_bytes"`
	ToolJSONBytes      uint64 `json:"tool_json_bytes"`
	ReplayBlobBytes    uint64 `json:"replay_blob_bytes"`
	AssistantTextBytes uint64 `json:"assistant_text_bytes"`
	DeliveredTextBytes uint64 `json:"delivered_text_bytes"`
	DeliveredBodyBytes uint64 `json:"delivered_body_bytes"`
	FileReadAttempts   uint64 `json:"file_read_attempts"`
	// FileReads counts successful whole-file operations, not OS read syscalls.
	FileReads uint64 `json:"file_reads"`
	// FileReadBytes includes bytes obtained before any content validation failure.
	FileReadBytes uint64 `json:"file_read_bytes"`
}

func (w *Worker) snapshotLedger() Ledger { w.mu.Lock(); defer w.mu.Unlock(); return w.ledger }

type observedModel struct {
	model.Model
	worker     *Worker
	seen       int
	inputBytes int64
}

func (m *observedModel) Generate(ctx context.Context, r model.Request) (response model.Response, err error) {
	if m.worker.events != nil {
		end := m.worker.operation("model", m.ModelID(), "", "")
		defer func() { end(err) }()
	}
	if r.Messages().Len() < m.seen {
		return model.Response{}, fmt.Errorf("probe history truncated")
	}
	w := m.worker
	w.mu.Lock()
	w.ledger.ModelCalls++
	for _, msg := range r.Messages().Slice(m.seen, r.Messages().Len()).All() {
		if w.cfg.Compaction {
			m.inputBytes += int64(len(msg.Text()) + 32)
			for _, reasoning := range msg.Reasoning().All() {
				m.inputBytes += int64(len(reasoning))
			}
			for _, call := range msg.ToolCalls().All() {
				m.inputBytes += int64(call.Arguments().Len())
			}
			for _, result := range msg.ToolResults().All() {
				m.inputBytes += int64(result.Data().Len())
			}
			for _, block := range msg.Replay().Blocks().All() {
				m.inputBytes += int64(block.Len())
			}
		}
		if msg.Role() != model.User {
			continue
		}
		if strings.HasPrefix(msg.Text(), "probe round ") {
			w.ledger.PromptBytes += uint64(len(msg.Text()))
		} else {
			w.ledger.DeliveredTextBytes += uint64(len(msg.Text()))
			for line := range strings.SplitSeq(msg.Text(), "\n") {
				if strings.HasPrefix(line, "probe-msg|") {
					w.ledger.DeliveredBodyBytes += uint64(len(line))
				}
			}
		}
	}
	m.seen = r.Messages().Len()
	w.mu.Unlock()
	response, err = m.Model.Generate(ctx, r)
	if err != nil {
		return response, err
	}
	w.mu.Lock()
	if w.cfg.Compaction {
		response.InputTokenCount = &model.TokenCount{Known: true, Tokens: (m.inputBytes + int64(len(r.SystemPrompt())) + 3) / 4, Source: "fake_history_bytes", Accuracy: "fixture"}
	}
	w.ledger.AssistantTextBytes += uint64(len(response.Message.Text()))
	for _, call := range response.Message.ToolCalls().All() {
		w.ledger.ToolArgumentBytes += uint64(call.Arguments().Len())
		w.ledger.ReplayBlobBytes += uint64(w.cfg.ReplayBytes)
	}
	w.mu.Unlock()
	return response, nil
}

// fakeModel validates newly appended inputs without retaining copies of history.
type fakeModel struct {
	identity               string
	toolBytes, replayBytes int
	seen, rounds           int
	pending                bool
}

func (m *fakeModel) ModelID() string { return m.identity }
func (m *fakeModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	if !strings.Contains(r.SystemPrompt(), "Resource probe for "+m.identity) {
		return model.Response{}, fmt.Errorf("fake request missing system identity %q", m.identity)
	}
	if r.Tools().Len() != 1 || r.Tools().At(0).Name() != "bench_echo" {
		return model.Response{}, fmt.Errorf("fake request requires only bench_echo, got %d tool declarations", r.Tools().Len())
	}
	if r.Messages().Len() <= m.seen {
		return model.Response{}, fmt.Errorf("missing new fake input")
	}
	newRound := -1
	pendingID := ""
	results := 0
	users := 0
	for _, msg := range r.Messages().Slice(m.seen, r.Messages().Len()).All() {
		switch msg.Role() {
		case model.User:
			users++
			if strings.HasPrefix(msg.Text(), "probe round ") {
				if msg.Text() != fmt.Sprintf("probe round %d", m.rounds) || newRound >= 0 || m.pending {
					return model.Response{}, fmt.Errorf("unexpected fake round")
				}
				newRound = m.rounds
			} else if !strings.HasPrefix(msg.Text(), "[Message ") {
				return model.Response{}, fmt.Errorf("unexpected fake user")
			}
		case model.Tool:
			if !m.pending || msg.ToolResults().Len() != 1 {
				return model.Response{}, fmt.Errorf("unexpected fake result")
			}
			result := msg.ToolResults().At(0)
			var value tool.TextResult
			if result.CallID() != pendingID || pendingID == "" || result.HasError() || result.Data().Decode(&value) != nil || value.Text != toolPayload(m.rounds-1, m.toolBytes) {
				return model.Response{}, fmt.Errorf("corrupt fake tool result")
			}
			results++
		case model.Assistant:
			if msg.ToolCalls().Len() > 0 {
				if !m.pending || msg.ToolCalls().Len() != 1 {
					return model.Response{}, fmt.Errorf("unexpected fake call history")
				}
				call := msg.ToolCalls().At(0)
				nativeID := call.ProviderID()
				if nativeID == "" {
					nativeID = call.ID()
				}
				if nativeID != fmt.Sprintf("%s-call-%d", m.identity, m.rounds-1) || call.Arguments().String() != fmt.Sprintf(`{"round":%d}`, m.rounds-1) {
					return model.Response{}, fmt.Errorf("corrupt fake call history")
				}
				pendingID = call.ID()
			}
		default:
			return model.Response{}, fmt.Errorf("unexpected fake role")
		}
	}
	if (m.pending && results != 1) || (!m.pending && results != 0) || (newRound < 0 && results == 0 && users == 0) {
		return model.Response{}, fmt.Errorf("unexpected fake continuation")
	}
	m.seen = r.Messages().Len()
	m.pending = false
	message := model.MessageInput{Role: model.Assistant}
	response := model.Response{StopReason: model.Complete}
	if newRound >= 0 {
		args := json.RawMessage(fmt.Sprintf(`{"round":%d}`, newRound))
		message.ToolCalls = []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: fmt.Sprintf("%s-call-%d", m.identity, newRound), Name: "bench_echo", Arguments: args})}
		message.Replay = model.NewReplay("fake", m.identity, "", []model.JSON{model.NewJSON([]byte(fmt.Sprintf(`{"opaque":%q}`, strings.Repeat("s", m.replayBytes))))})
		response.StopReason = model.ToolCalls
		m.rounds++
		m.pending = true
	} else {
		message.Text = fmt.Sprintf("done %d", m.rounds-1)
	}
	response.Message = model.NewMessage(message)
	return response, nil
}

// BodyTraffic counts HTTP body bytes actually read/written, excluding headers.
type BodyTraffic struct {
	Requests      uint64 `json:"requests"`
	RequestBytes  uint64 `json:"request_bytes"`
	ResponseBytes uint64 `json:"response_bytes"`
	Failures      uint64 `json:"failures"`
}

// HTTPTraffic keeps fixture control requests out of provider workload counts.
type HTTPTraffic struct {
	Provider BodyTraffic `json:"provider"`
	Control  BodyTraffic `json:"control"`
}
type trafficCounter struct {
	mu    sync.Mutex
	value HTTPTraffic
}

func (t *trafficCounter) add(control bool, f func(*BodyTraffic)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := &t.value.Provider
	if control {
		v = &t.value.Control
	}
	f(v)
}
func (t *trafficCounter) snapshot() HTTPTraffic { t.mu.Lock(); defer t.mu.Unlock(); return t.value }
func controlPath(path string) bool {
	return path == "/register" || path == "/stats" || path == "/verify" || path == "/wait-observations"
}

type countedBody struct {
	io.ReadCloser
	count func(int)
}

func (b countedBody) Read(p []byte) (int, error) {
	n, e := b.ReadCloser.Read(p)
	b.count(n)
	return n, e
}

type workerTransport struct{ worker *Worker }

func (t *workerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := t.worker
	control := controlPath(r.URL.Path)
	if !control && w.requestGate != nil && w.requestRemaining.Add(-1) >= 0 {
		select {
		case w.requestBlocked <- struct{}{}:
		case <-r.Context().Done():
			if r.Body != nil {
				_ = r.Body.Close()
			}
			return nil, r.Context().Err()
		}
		select {
		case <-w.requestGate:
		case <-r.Context().Done():
			if r.Body != nil {
				_ = r.Body.Close()
			}
			return nil, r.Context().Err()
		}
	}
	w.traffic.add(control, func(v *BodyTraffic) { v.Requests++ })
	if r.Body != nil {
		r.Body = countedBody{r.Body, func(n int) { w.traffic.add(control, func(v *BodyTraffic) { v.RequestBytes += uint64(n) }) }}
	}
	response, err := w.transport.RoundTrip(r)
	if err != nil {
		w.traffic.add(control, func(v *BodyTraffic) { v.Failures++ })
		return nil, err
	}
	if response.StatusCode >= 400 {
		w.traffic.add(control, func(v *BodyTraffic) { v.Failures++ })
	}
	response.Body = countedBody{response.Body, func(n int) { w.traffic.add(control, func(v *BodyTraffic) { v.ResponseBytes += uint64(n) }) }}
	return response, nil
}

// ConnState is attached to the fixture server to count accepted TCP connections.
func (f *Fixture) ConnState(_ net.Conn, state http.ConnState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch state {
	case http.StateNew:
		f.stats.Connections++
		f.stats.ActiveConnections++
	case http.StateClosed, http.StateHijacked:
		f.stats.ActiveConnections--
	}
}

type fixtureWriter struct {
	http.ResponseWriter
	bytes  uint64
	status int
}

func (w *fixtureWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *fixtureWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	n, e := w.ResponseWriter.Write(p)
	w.bytes += uint64(n)
	return n, e
}

func (w *Worker) diagnostic() bool {
	return w.cfg.ProfileDir != "" || w.cfg.Events != "" || w.cfg.Trace != ""
}

type diagnosticEvent struct {
	Phase      string `json:"phase"`
	TimeNS     int64  `json:"time_ns"`
	Ledger     Ledger `json:"ledger"`
	Failed     bool   `json:"failed"`
	Agent      string `json:"agent,omitempty"`
	TaskID     string `json:"task_id,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	DurationNS int64  `json:"duration_ns,omitempty"`
}

func (w *Worker) emit(value diagnosticEvent) {
	w.eventsMu.Lock()
	err := json.NewEncoder(w.events).Encode(value)
	w.eventsMu.Unlock()
	if err != nil {
		w.fail(err)
	}
}
func (w *Worker) event(phase string, ledger Ledger, err error) {
	if w.events != nil {
		w.emit(diagnosticEvent{Phase: phase, TimeNS: time.Now().UnixNano(), Ledger: ledger, Failed: err != nil})
	}
}
func (w *Worker) operation(kind, agent, taskID, toolID string) func(error) {
	started := time.Now()
	value := diagnosticEvent{Phase: kind + "_start", TimeNS: started.UnixNano(), Ledger: w.snapshotLedger(), Agent: agent, TaskID: taskID, ToolCallID: toolID}
	w.emit(value)
	return func(err error) {
		value.Phase = kind + "_end"
		value.TimeNS = time.Now().UnixNano()
		value.DurationNS = time.Since(started).Nanoseconds()
		value.Ledger = w.snapshotLedger()
		value.Failed = err != nil
		w.emit(value)
	}
}

func (w *Worker) writeProfiles(name string) error {
	if w.cfg.ProfileDir == "" {
		return nil
	}
	if name == "" || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
		return fmt.Errorf("invalid checkpoint name")
	}
	for _, kind := range []string{"heap", "allocs", "block", "goroutine"} {
		f, err := os.Create(filepath.Join(w.cfg.ProfileDir, name+"-"+kind+".pprof"))
		if err != nil {
			return err
		}
		err = pprof.Lookup(kind).WriteTo(f, 0)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}
