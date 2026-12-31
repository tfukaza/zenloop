package resourceprobe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tfukaza/zenloop/code/brokerclient"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/compaction"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// WorkerConfig selects a fully local scripted workload. Only a synthetic benchmark credential is used.
type WorkerConfig struct {
	Compaction                                                 bool
	Provider, Mode, Socket, Fixture, TranscriptDir, ProfileDir string
	Agents                                                     int
	ToolBytes, ReplayBytes                                     int
	FileTool, Events, Trace                                    string
}

// Command is the newline-delimited control protocol used by the external sampler.
// Publish Count is per recipient agent, or the publication count for one channel.
type Command struct {
	Kind         string            `json:"kind"`
	Active       int               `json:"active"`
	Rounds       int               `json:"rounds"`
	BlockRequest bool              `json:"block_request"`
	Block        bool              `json:"block"`
	Name         string            `json:"name"`
	AgentIDs     []string          `json:"agent_ids"`
	Channel      messaging.QueueID `json:"channel"`
	Count        int               `json:"count"`
	Bytes        int               `json:"bytes"`
	Urgency      messaging.Urgency `json:"urgency"`
	Offset       int               `json:"offset"`
	Batch        string            `json:"batch"`
}

// Stats includes cumulative allocation counters and normalized OS high-water RSS.
type Stats struct {
	HTTP          HTTPTraffic `json:"http"`
	StackInuse    uint64      `json:"stack_inuse"`
	StackSys      uint64      `json:"stack_sys"`
	Sys           uint64      `json:"sys"`
	HeapIdle      uint64      `json:"heap_idle"`
	HeapReleased  uint64      `json:"heap_released"`
	PauseTotalNS  uint64      `json:"pause_total_ns"`
	GCCPUFraction float64     `json:"gc_cpu_fraction"`
	HighWaterRSS  uint64      `json:"high_water_rss"`
	HeapAlloc     uint64      `json:"heap_alloc"`
	HeapInuse     uint64      `json:"heap_inuse"`
	HeapSys       uint64      `json:"heap_sys"`
	TotalAlloc    uint64      `json:"total_alloc"`
	Mallocs       uint64      `json:"mallocs"`
	Frees         uint64      `json:"frees"`
	NumGC         uint32      `json:"num_gc"`
	Goroutines    int         `json:"goroutines"`
	PeekCalls     uint64      `json:"peek_calls"`
	ConsumeCalls  uint64      `json:"consume_calls"`
}

// AgentStats records independently checked retained history and execution counts.
type AgentStats struct {
	ID              string `json:"id"`
	Model           string `json:"model"`
	Tools           int    `json:"tools"`
	Completions     int    `json:"completions"`
	Messages        int    `json:"messages"`
	HistoryMessages int    `json:"history_messages"`
}

// Publication permits the driver to check exact intended recipient/model pairs.
type Publication struct {
	ID         messaging.MessageID `json:"id"`
	Queue      messaging.QueueID   `json:"queue"`
	From       string              `json:"from"`
	Sequence   int                 `json:"sequence"`
	SentNS     int64               `json:"sent_ns"`
	AdmittedNS int64               `json:"admitted_ns"`
	Bytes      int                 `json:"bytes"`
	Recipients int                 `json:"recipients"`
}

// Reply is one response to a control command. Error invalidates the trial.
type Reply struct {
	Ledger       Ledger              `json:"ledger"`
	Inboxes      []messaging.QueueID `json:"inboxes,omitempty"`
	IDs          []string            `json:"ids,omitempty"`
	Models       []string            `json:"models,omitempty"`
	Sender       string              `json:"sender,omitempty"`
	Channel      messaging.QueueID   `json:"channel,omitempty"`
	Stats        Stats               `json:"stats"`
	Agents       []AgentStats        `json:"agents,omitempty"`
	Publications []Publication       `json:"publications,omitempty"`
	Error        string              `json:"error,omitempty"`
}

type trackedBroker struct {
	messaging.Broker
	mu            sync.Mutex
	agents        map[string]*trackedAgent
	initial       bool
	peek, consume atomic.Uint64
}
type trackedAgent struct {
	messaging.Agent
	broker      *trackedBroker
	initialDone chan struct{}
	initialOnce sync.Once
	initialErr  error
}

func (b *trackedBroker) Register(ctx context.Context, id string) (messaging.Agent, error) {
	a, err := b.Broker.Register(ctx, id)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	tracked := &trackedAgent{Agent: a, broker: b}
	if b.initial {
		tracked.initialDone = make(chan struct{})
	}
	b.agents[id] = tracked
	b.mu.Unlock()
	return tracked, nil
}
func (a *trackedAgent) Peek(ctx context.Context, opts messaging.ReadOptions) ([]messaging.Message, error) {
	a.broker.peek.Add(1)
	return a.Agent.Peek(ctx, opts)
}
func (a *trackedAgent) Consume(ctx context.Context, opts messaging.ReadOptions, h messaging.Handler) (int, error) {
	a.broker.consume.Add(1)
	n, err := a.Agent.Consume(ctx, opts, h)
	if a.initialDone != nil {
		a.initialOnce.Do(func() { a.initialErr = err; close(a.initialDone) })
	}
	return n, err
}
func (b *trackedBroker) agent(id string) *trackedAgent {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.agents[id]
}

// waitInitial separates remote registration reconciliation from steady idle work.
func (a *trackedAgent) waitInitial(ctx context.Context) error {
	select {
	case <-a.initialDone:
		return a.initialErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Worker owns sessions, one selected broker, and bounded script execution.
// Execute is serialized by the controller; SDK tool/model work is concurrent.
type Worker struct {
	tracing                      *tracing.Provider
	cfg                          WorkerConfig
	ctx                          context.Context
	cancel                       context.CancelFunc
	client                       *http.Client
	transport                    *http.Transport
	sessions                     []*sdk.Session
	models                       []string
	broker                       *trackedBroker
	sender                       messaging.Agent
	gate                         chan struct{}
	blocked                      chan struct{}
	done                         chan struct{}
	active, rounds               int
	mu                           sync.Mutex
	errors                       []error
	tools                        []atomic.Int64
	profile                      *os.File
	closed                       bool
	released                     bool
	waited                       bool
	gateRound                    int
	requestGate, requestBlocked  chan struct{}
	requestRemaining             atomic.Int64
	traffic                      trafficCounter
	ledger                       Ledger
	events, traceFile            *os.File
	profileStarted, traceStarted bool
	finalPeek, finalConsume      uint64
	eventsMu                     sync.Mutex
}

type diagnostics struct {
	tracing.ProcessorBase
	worker *Worker
}

func (p diagnostics) OnEvent(_ context.Context, e tracing.Event) {
	if outcome := e.Attributes["outcome"]; outcome != "" && outcome != "success" {
		p.worker.fail(fmt.Errorf("sdk diagnostic %s: %s", e.Kind, outcome))
	}
}

// NewWorker constructs real SDK sessions and optionally binds their own inboxes.
func NewWorker(parent context.Context, cfg WorkerConfig) (w *Worker, err error) {
	if err := os.Setenv("ZENLOOP_RESOURCEPROBE_KEY", "test-key"); err != nil {
		return nil, err
	}
	if cfg.Compaction && cfg.Provider != "fake" {
		return nil, fmt.Errorf("compaction probe requires deterministic fake model")
	}
	if cfg.Agents < 0 || cfg.Agents > 32 || (cfg.Agents == 0 && (cfg.Provider != "fake" || cfg.Mode != "disabled")) {
		return nil, fmt.Errorf("agents must be 1..32, or zero for the disabled fake control")
	}
	if cfg.ToolBytes == 0 {
		cfg.ToolBytes = 4096
	}
	if cfg.ToolBytes != 4096 && cfg.ToolBytes != 65536 {
		return nil, fmt.Errorf("tool bytes must be 4096 or 65536")
	}
	if cfg.ReplayBytes < 0 || cfg.ReplayBytes > 65536 {
		return nil, fmt.Errorf("invalid replay bytes")
	}
	if cfg.Provider != "fake" && cfg.ReplayBytes == 0 {
		cfg.ReplayBytes = 1024
	}
	if cfg.Provider == "fake" && cfg.Fixture != "" {
		return nil, fmt.Errorf("fake model does not use a fixture")
	}
	if cfg.Provider != "fake" {
		endpoint, parseErr := url.Parse(cfg.Fixture)
		if parseErr != nil || endpoint.Scheme != "http" || endpoint.User != nil || (endpoint.Hostname() != "127.0.0.1" && endpoint.Hostname() != "localhost") || (endpoint.Path != "" && endpoint.Path != "/") || endpoint.RawQuery != "" || endpoint.Fragment != "" {
			return nil, fmt.Errorf("fixture must be a local HTTP URL")
		}
		port, parseErr := strconv.Atoi(endpoint.Port())
		if parseErr != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("fixture must have a valid local port")
		}
		cfg.Fixture = strings.TrimSuffix(cfg.Fixture, "/")
	}
	ctx, cancel := context.WithCancel(parent)
	w = &Worker{cfg: cfg, ctx: ctx, cancel: cancel, tools: make([]atomic.Int64, cfg.Agents)}
	constructed := w
	defer func() {
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_ = constructed.Close(cleanup)
		}
	}()
	w.tracing, err = tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{diagnostics{worker: w}}})
	if err != nil {
		return nil, err
	}
	if cfg.Provider != "fake" {
		w.transport = &http.Transport{MaxIdleConns: 64, MaxIdleConnsPerHost: 32, IdleConnTimeout: 30 * time.Second}
		w.client = &http.Client{Transport: &workerTransport{worker: w}, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return fmt.Errorf("fixture redirects are unsupported") }}
	}
	var broker messaging.Broker
	limits := messaging.Limits{MaxAgents: 512, MaxChannels: 64, MaxPendingMessages: 16384, MaxPendingBytes: 64 << 20, MaxInboxMessages: 256, MaxInboxBytes: 4 << 20, MaxMessageBytes: 64 << 10}
	switch cfg.Mode {
	case "disabled":
	case "embedded":
		broker, err = embedded.New(ctx, messaging.Config{Limits: limits})
	case "remote":
		broker, err = brokerclient.New(ctx, brokerclient.Config{SocketPath: cfg.Socket, Namespace: "demo"})
	default:
		return nil, fmt.Errorf("unknown backend %q", cfg.Mode)
	}
	if err != nil {
		return nil, err
	}
	if broker != nil {
		w.broker = &trackedBroker{Broker: broker, agents: make(map[string]*trackedAgent), initial: cfg.Mode == "remote"}
		w.sender, err = w.broker.Register(ctx, fmt.Sprintf("probe-%d-sender", os.Getpid()))
		if err != nil {
			return nil, err
		}
	}
	if cfg.ProfileDir != "" {
		if err = os.MkdirAll(cfg.ProfileDir, 0700); err != nil {
			return nil, err
		}
		w.profile, err = os.Create(filepath.Join(cfg.ProfileDir, "cpu.pprof"))
		if err != nil {
			return nil, err
		}
		if err = pprof.StartCPUProfile(w.profile); err != nil {
			return nil, err
		}
		w.profileStarted = true
		runtime.SetBlockProfileRate(1)
	}
	if cfg.Events != "" {
		w.events, err = os.Create(cfg.Events)
		if err != nil {
			return nil, err
		}
	}
	if cfg.Trace != "" {
		w.traceFile, err = os.Create(cfg.Trace)
		if err != nil {
			return nil, err
		}
		if err = trace.Start(w.traceFile); err != nil {
			return nil, err
		}
		w.traceStarted = true
	}
	for i := 0; i < cfg.Agents; i++ {
		identity := fmt.Sprintf("probe-%d-%d", os.Getpid(), i)
		var m model.Model
		var modelErr error
		if cfg.Provider == "fake" {
			m = &fakeModel{identity: identity, toolBytes: cfg.ToolBytes, replayBytes: cfg.ReplayBytes}
		} else {
			m, modelErr = Model(cfg.Provider, identity, cfg.Fixture, w.client)
		}
		if modelErr != nil {
			return nil, modelErr
		}
		if err = w.register(identity, 256); err != nil {
			return nil, err
		}
		m = &observedModel{Model: m, worker: w}
		index := i
		var binding messaging.Broker
		if w.broker != nil {
			binding = w.broker
		}
		callbacks := sdk.AgentCallbacks{}
		if cfg.Compaction {
			policy, policyErr := compaction.New(compaction.Config{InputWindowTokens: 1 << 30})
			if policyErr != nil {
				return nil, policyErr
			}
			callbacks.ManageContext = func(c sdk.ContextManagementContext) error {
				w.mu.Lock()
				w.ledger.ContextChecks++
				w.mu.Unlock()
				return policy.Compact(c)
			}
		}
		s, sessionErr := sdk.NewSession(ctx, &sdk.Agent{Name: identity, Parameters: agentctx.AgentParameters{Model: m, SystemPrompt: "Resource probe for " + identity, MaxModelCalls: 128}, Tools: []tool.Tool{w.echo(index)}, Callbacks: callbacks}, sdk.SessionConfig{Tracing: w.tracing, Messaging: binding, TranscriptDir: cfg.TranscriptDir})
		if sessionErr != nil {
			return nil, sessionErr
		}
		w.sessions = append(w.sessions, s)
		w.models = append(w.models, identity)
	}
	if cfg.Mode == "remote" {
		readyCtx, stop := context.WithTimeout(ctx, 30*time.Second)
		defer stop()
		for _, session := range w.sessions {
			if err = w.broker.agent(session.ID()).waitInitial(readyCtx); err != nil {
				return nil, fmt.Errorf("initial inbox reconciliation: %w", err)
			}
		}
	}
	return w, nil
}

func (w *Worker) register(identity string, rounds int) error {
	if w.cfg.Provider == "fake" {
		return nil
	}
	body, _ := json.Marshal(map[string]any{"model": identity, "rounds": rounds, "tool_bytes": w.cfg.ToolBytes, "replay_bytes": w.cfg.ReplayBytes})
	req, err := http.NewRequestWithContext(w.ctx, http.MethodPost, w.cfg.Fixture+"/register", strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	response, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("fixture registration: %s", response.Status)
	}
	return nil
}
func (w *Worker) fail(err error) { w.mu.Lock(); defer w.mu.Unlock(); w.errors = append(w.errors, err) }
func (w *Worker) failure() error { w.mu.Lock(); defer w.mu.Unlock(); return errors.Join(w.errors...) }

func (w *Worker) echo(index int) tool.Tool {
	return workerTool1{Spec: tool.Definition{Name: "bench_echo", Description: "Return a deterministic sized payload.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"round": map[string]any{"type": "integer"}}, "required": []string{"round"}, "additionalProperties": false}, OutputSchema: tool.TextSchema()}, Fn: func(ctx tool.Context, args json.RawMessage) (output json.RawMessage, err error) {
		if w.events != nil {
			end := w.operation("tool", w.models[index], "", ctx.CallID)
			defer func() { end(err) }()
		}
		var input struct {
			Round int `json:"round"`
		}
		if err := tool.DecodeArguments(args, &input); err != nil {
			return nil, err
		}
		if input.Round != int(w.tools[index].Load()) {
			return nil, fmt.Errorf("unexpected tool round %d", input.Round)
		}
		if input.Round == w.gateRound && w.gate != nil {
			select {
			case w.blocked <- struct{}{}:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			select {
			case <-w.gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		payload := toolPayload(input.Round, w.cfg.ToolBytes)
		if w.cfg.FileTool != "" {
			w.mu.Lock()
			w.ledger.FileReadAttempts++
			w.mu.Unlock()
			data, err := os.ReadFile(w.cfg.FileTool)
			w.mu.Lock()
			w.ledger.FileReadBytes += uint64(len(data))
			if err == nil {
				w.ledger.FileReads++
			}
			w.mu.Unlock()
			if err != nil {
				return nil, err
			}
			if len(data) != w.cfg.ToolBytes || strings.Trim(string(data), "x") != "" {
				return nil, fmt.Errorf("file tool needs exactly %d x bytes", w.cfg.ToolBytes)
			}
			prefix := fmt.Sprintf("tool round %d:", input.Round)
			copy(data, prefix)
			payload = string(data)
		}
		data := tool.Text(payload)
		w.tools[index].Add(1)
		w.mu.Lock()
		w.ledger.ToolCalls++
		w.ledger.ToolTextBytes += uint64(len(payload))
		w.ledger.ToolJSONBytes += uint64(len(data))
		w.mu.Unlock()
		return data, nil
	}}
}

// Ready returns routing identities after all sessions and registrations exist.
func (w *Worker) Ready() Reply {
	r := Reply{Stats: w.stats(), Ledger: w.snapshotLedger(), Models: append([]string{}, w.models...)}
	for _, s := range w.sessions {
		r.IDs = append(r.IDs, s.ID())
		if w.broker != nil {
			r.Inboxes = append(r.Inboxes, s.Inbox())
		}
	}
	if w.sender != nil {
		r.Sender = w.sender.ID()
	}
	return r
}

// Execute applies one control command. It never consumes queues outside the SDK.
func (w *Worker) Execute(ctx context.Context, c Command) (r Reply, err error) {
	defer func() {
		r.Stats = w.stats()
		r.Ledger = w.snapshotLedger()
		w.event(c.Kind, r.Ledger, err)
		if err != nil {
			r.Error = err.Error()
		}
	}()
	switch c.Kind {
	case "stats":
		return r, w.failure()
	case "start":
		if w.released || (w.done != nil && !w.waited) || c.Active < 1 || c.Active > len(w.sessions) || c.Rounds < 1 || w.rounds+c.Rounds > 256 || (w.active != 0 && c.Active != w.active) || (c.BlockRequest && w.cfg.Provider == "fake") {
			return r, fmt.Errorf("invalid start")
		}
		offset := w.rounds
		w.active, w.rounds, w.waited = c.Active, w.rounds+c.Rounds, false
		w.gate, w.blocked = nil, nil
		w.gateRound = offset
		if c.Block {
			w.gate = make(chan struct{})
			w.blocked = make(chan struct{}, c.Active)
		}
		w.requestGate, w.requestBlocked = nil, nil
		if c.BlockRequest {
			w.requestGate = make(chan struct{})
			w.requestBlocked = make(chan struct{}, c.Active)
			w.requestRemaining.Store(int64(c.Active))
		}
		w.done = make(chan struct{})
		var group sync.WaitGroup
		for i := 0; i < c.Active; i++ {
			group.Add(1)
			go func(index int) {
				defer group.Done()
				if e := w.runRounds(index, offset, c.Rounds); e != nil {
					w.fail(e)
				}
			}(i)
		}
		go func() { group.Wait(); close(w.done) }()
	case "wait-request-blocked":
		if w.requestBlocked == nil {
			return r, fmt.Errorf("no request barrier")
		}
		for range w.active {
			select {
			case <-w.requestBlocked:
			case <-w.done:
				return r, fmt.Errorf("work ended before request barrier: %w", w.failure())
			case <-ctx.Done():
				return r, ctx.Err()
			}
		}
	case "release-request":
		if w.requestGate == nil {
			return r, fmt.Errorf("no request gate")
		}
		select {
		case <-w.requestGate:
			return r, fmt.Errorf("already released")
		default:
			close(w.requestGate)
		}
	case "wait-blocked":
		if w.blocked == nil {
			return r, fmt.Errorf("no blocked workload")
		}
		for i := 0; i < w.active; i++ {
			select {
			case <-w.blocked:
			case <-w.done:
				return r, fmt.Errorf("work ended before tool barrier: %w", w.failure())
			case <-ctx.Done():
				return r, ctx.Err()
			}
		}
	case "release":
		if w.gate == nil {
			return r, fmt.Errorf("no tool gate")
		}
		select {
		case <-w.gate:
			return r, fmt.Errorf("already released")
		default:
			close(w.gate)
		}
	case "wait", "verify":
		if w.done != nil {
			select {
			case <-w.done:
			case <-ctx.Done():
				return r, ctx.Err()
			}
		}
		for _, s := range w.sessions {
			if err = s.WaitIdle(ctx); err != nil {
				return r, err
			}
		}
		if err = w.failure(); err != nil {
			return r, err
		}
		w.waited = true
		if c.Kind == "wait" {
			return r, nil
		}
		for i, s := range w.sessions {
			var a AgentStats
			a, err = w.checkHistory(i, s)
			if err != nil {
				return r, err
			}
			r.Agents = append(r.Agents, a)
		}
	case "checkpoint", "retained-gc", "after-release-gc":
		if !w.diagnostic() {
			return r, fmt.Errorf("diagnostics are disabled")
		}
		if c.Kind == "after-release-gc" && !w.released {
			return r, fmt.Errorf("sessions have not been released")
		}
		if c.Kind == "retained-gc" && w.done != nil && !w.waited {
			return r, fmt.Errorf("checkpoint requires waited workload")
		}
		if c.Kind != "checkpoint" {
			runtime.GC()
		}
		name := c.Name
		if name == "" {
			name = c.Kind
		}
		if err = w.writeProfiles(name); err != nil {
			return r, err
		}
	case "release-sessions":
		return r, w.releaseSessions(ctx)
	case "create_channel":
		if w.broker == nil || len(w.sessions) == 0 {
			return r, fmt.Errorf("channel creation needs a registered session")
		}
		r.Channel, err = w.broker.agent(w.sessions[0].ID()).CreateChannel(ctx, c.Name, messaging.ChannelOptions{})
	case "subscribe":
		if w.broker == nil || c.Name == "" {
			return r, fmt.Errorf("subscription needs backend/name")
		}
		for _, s := range w.sessions {
			r.Channel, err = w.broker.agent(s.ID()).Subscribe(ctx, c.Name, messaging.ChannelOptions{})
			if err != nil {
				return r, err
			}
		}
	case "publish":
		return w.publish(ctx, c)
	case "close":
		return r, w.Close(ctx)
	default:
		return r, fmt.Errorf("unknown command %q", c.Kind)
	}
	return r, nil
}

func (w *Worker) runRounds(index, offset, rounds int) error {
	s := w.sessions[index]
	for round := offset; round < offset+rounds; round++ {
		message := fmt.Sprintf("probe round %d", round)
		handle, err := s.Submit(w.ctx, sdk.Operation{Input: &sdk.UserMessage{Text: message}, Urgency: messaging.Normal})
		if err != nil {
			return err
		}
		err = handle.Wait(w.ctx)
		if err != nil {
			return err
		}
		var end func(error)
		if w.events != nil {
			end = w.operation("task", w.models[index], string(handle.ID()), "")
		}
		result, err := s.Wait(w.ctx)
		if end != nil {
			end(err)
		}
		if err != nil {
			return err
		}
		if result.ToolCalls != 1 || result.Text != fmt.Sprintf("done %d", round) {
			return fmt.Errorf("round %d: calls=%d text=%q", round, result.ToolCalls, result.Text)
		}
		w.mu.Lock()
		w.ledger.Rounds++
		w.mu.Unlock()
	}
	return nil
}

func (w *Worker) publish(ctx context.Context, c Command) (Reply, error) {
	r := Reply{}
	if w.sender == nil || c.Count < 1 || c.Count > 256 || c.Bytes < 96 || c.Bytes > 64<<10 || c.Batch == "" || strings.ContainsAny(c.Batch, "|\n") {
		return r, fmt.Errorf("invalid publication workload")
	}
	destinations := c.AgentIDs
	if c.Channel != "" {
		if len(destinations) > 0 {
			return r, fmt.Errorf("choose agent IDs or channel")
		}
		destinations = []string{string(c.Channel)}
	}
	if len(destinations) == 0 {
		return r, fmt.Errorf("publication needs destinations")
	}
	for _, destination := range destinations {
		for i := 0; i < c.Count; i++ {
			sequence := c.Offset + i
			sent := time.Now().UnixNano()
			body, err := MessageBody(c.Batch, sequence, sent, c.Bytes)
			if err != nil {
				return r, err
			}
			out := messaging.Outgoing{Body: body, Urgency: c.Urgency}
			var receipt messaging.Receipt
			if c.Channel != "" {
				receipt, err = w.sender.Publish(ctx, c.Channel, out)
			} else {
				receipt, err = w.sender.Send(ctx, destination, out)
			}
			if err != nil {
				return r, err
			}
			r.Publications = append(r.Publications, Publication{ID: receipt.MessageID, Queue: receipt.Queue, From: w.sender.ID(), Sequence: sequence, SentNS: sent, AdmittedNS: time.Now().UnixNano(), Bytes: c.Bytes, Recipients: receipt.Recipients})
		}
	}
	return r, nil
}

// MessageBody constructs an exactly sized publication with an independently parseable timestamp.
func MessageBody(batch string, sequence int, sent int64, size int) (string, error) {
	prefix := fmt.Sprintf("probe-msg|%s|%d|%d|", batch, sequence, sent)
	if len(prefix) > size {
		return "", fmt.Errorf("message body too small")
	}
	return prefix + strings.Repeat("x", size-len(prefix)), nil
}

func (w *Worker) checkHistory(index int, a *sdk.Session) (AgentStats, error) {
	history := a.History()
	result := AgentStats{ID: a.ID(), Model: w.models[index], HistoryMessages: history.Len()}
	expectedRound := 0
	seen := make(map[string]bool)
	for i, m := range history.All() {
		switch m.Role() {
		case model.User:
			if strings.HasPrefix(m.Text(), "probe round ") {
				if m.Text() != fmt.Sprintf("probe round %d", expectedRound) {
					return result, fmt.Errorf("history round ordering")
				}
				expectedRound++
			} else if strings.HasPrefix(m.Text(), "[Message ") {
				for _, line := range strings.Split(m.Text(), "\n") {
					if strings.HasPrefix(line, "probe-msg|") {
						parts := strings.SplitN(line, "|", 5)
						if len(parts) != 5 || seen[parts[1]+"|"+parts[2]] || strings.Trim(parts[4], "x") != "" {
							return result, fmt.Errorf("corrupt or duplicate history delivery")
						}
						seen[parts[1]+"|"+parts[2]] = true
						result.Messages++
					}
				}
			} else {
				return result, fmt.Errorf("unexpected retained user content")
			}
		case model.Tool:
			if i == 0 || history.At(i-1).Role() != model.Assistant || m.ToolResults().Len() != 1 {
				return result, fmt.Errorf("unbalanced tool history")
			}
			var value tool.TextResult
			if err := m.ToolResults().At(0).Data().Decode(&value); err != nil || value.Text != toolPayload(result.Tools, w.cfg.ToolBytes) || m.ToolResults().At(0).HasError() {
				return result, fmt.Errorf("incorrect retained tool result")
			}
			result.Tools++
		case model.Assistant:
			if m.ToolCalls().Len() == 0 {
				result.Completions++
			} else if m.Replay().Empty() {
				return result, fmt.Errorf("lost native replay")
			}
		default:
			return result, fmt.Errorf("unknown history role")
		}
	}
	if result.Tools != int(w.tools[index].Load()) || result.Tools != expectedRound {
		return result, fmt.Errorf("missing rounds/tools in history")
	}
	return result, nil
}

func (w *Worker) stats() Stats {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	s := Stats{PeekCalls: w.finalPeek, ConsumeCalls: w.finalConsume, HTTP: w.traffic.snapshot(), StackInuse: m.StackInuse, StackSys: m.StackSys, Sys: m.Sys, HeapIdle: m.HeapIdle, HeapReleased: m.HeapReleased, PauseTotalNS: m.PauseTotalNs, GCCPUFraction: m.GCCPUFraction, HighWaterRSS: highWaterRSS(), HeapAlloc: m.HeapAlloc, HeapInuse: m.HeapInuse, HeapSys: m.HeapSys, TotalAlloc: m.TotalAlloc, Mallocs: m.Mallocs, Frees: m.Frees, NumGC: m.NumGC, Goroutines: runtime.NumGoroutine()}
	if w.broker != nil {
		s.PeekCalls = w.broker.peek.Load()
		s.ConsumeCalls = w.broker.consume.Load()
	}
	return s
}

// releaseSessions joins owned work and drops histories without forcing collection.
func (w *Worker) releaseSessions(ctx context.Context) error {
	if w.released {
		return nil
	}
	w.cancel()
	var errs []error
	for _, s := range w.sessions {
		errs = append(errs, s.Close(ctx))
	}
	if w.done != nil {
		select {
		case <-w.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if w.broker != nil {
		errs = append(errs, w.broker.Close(ctx))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if w.transport != nil {
		w.transport.CloseIdleConnections()
	}
	if w.broker != nil {
		w.finalPeek = w.broker.peek.Load()
		w.finalConsume = w.broker.consume.Load()
	}
	w.sessions = nil
	w.models = nil
	w.sender = nil
	w.broker = nil
	w.client = nil
	w.transport = nil
	w.released = true
	return nil
}

// Close cancels and joins owned work and closes diagnostic output.
func (w *Worker) Close(ctx context.Context) error {
	if w.closed {
		return nil
	}
	if err := w.releaseSessions(ctx); err != nil {
		return err
	}
	w.closed = true
	var errs []error
	errs = append(errs, w.tracing.Shutdown(ctx))
	if w.profile != nil {
		if w.profileStarted {
			pprof.StopCPUProfile()
			runtime.SetBlockProfileRate(0)
		}
		errs = append(errs, w.profile.Close())
	}
	if w.traceFile != nil {
		if w.traceStarted {
			trace.Stop()
		}
		errs = append(errs, w.traceFile.Close())
	}
	if w.events != nil {
		errs = append(errs, w.events.Close())
		w.events = nil
	}
	return errors.Join(errs...)
}

const (
	workerTool1Name        = "workerTool1"
	workerTool1Description = "Execute a runtime-configured tool contract."
)

type workerTool1 struct {
	Spec tool.Definition
	Fn   func(tool.Context, json.RawMessage) (json.RawMessage, error)
}

func (t workerTool1) Run(ctx tool.Context, args json.RawMessage) (json.RawMessage, error) {
	if t.Fn == nil {
		return nil, fmt.Errorf("tool %q has no implementation", t.Spec.Name)
	}
	return t.Fn(ctx, args)
}

func (t workerTool1) ConfigureDefinition(d *tool.Definition) { *d = t.Spec }
