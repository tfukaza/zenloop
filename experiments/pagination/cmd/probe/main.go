// Command probe measures experimental pagination in fresh processes.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/credential"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/experiments/pagination"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type snapshot struct {
	HeapAlloc    uint64  `json:"heap_alloc"`
	TotalAlloc   uint64  `json:"total_alloc"`
	Mallocs      uint64  `json:"mallocs"`
	Goroutines   int     `json:"goroutines"`
	CPU          float64 `json:"cpu_seconds"`
	HighWaterRSS int64   `json:"high_water_rss_bytes"`
}

func snap() snapshot {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	cpu, rss := resources()
	return snapshot{m.HeapAlloc, m.TotalAlloc, m.Mallocs, runtime.NumGoroutine(), cpu, rss}
}

type agentResult struct {
	Pages            int               `json:"pages"`
	Entries          int               `json:"entries"`
	Digest           string            `json:"digest"`
	OutputBytes      int64             `json:"output_bytes"`
	CursorBytes      int64             `json:"cursor_bytes"`
	FirstPageSeconds float64           `json:"first_page_seconds"`
	ModelCalls       int               `json:"model_calls"`
	HTTPRequests     int               `json:"http_requests"`
	HTTPBytes        int64             `json:"http_bytes"`
	Stats            *pagination.Stats `json:"stats"`
	AfterClose       *pagination.Stats `json:"after_close"`
}
type tracker struct {
	production tool.Tool
	files      *workspace.FS
	strategy   string
	lastRaw    json.RawMessage
	nextLine   *int
	mu         sync.Mutex
	engine     *pagination.Engine
	query      pagination.Query
	maxPages   int
	result     agentResult
	last       pagination.Page
	hash       hash.Hash
}

func (t *tracker) next(ctx context.Context, cursor string) (pagination.Page, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	start := time.Now()
	var p pagination.Page
	var raw json.RawMessage
	var err error
	if t.production != nil {
		p, raw, err = t.productionPage(ctx, t.arguments())
	} else {
		p, err = t.engine.Next(ctx, t.query, cursor)
	}
	if err != nil {
		return p, err
	}
	if t.result.Pages == 0 {
		t.result.FirstPageSeconds = time.Since(start).Seconds()
	}
	t.result.Pages++
	t.result.Entries += len(p.Entries)
	b := raw
	if b == nil {
		b, err = json.Marshal(p)
	}
	if err != nil {
		return p, err
	}
	t.result.OutputBytes += int64(len(b))
	t.result.CursorBytes += int64(len(p.NextCursor))
	for _, v := range p.Entries {
		b, _ := json.Marshal(v)
		t.hash.Write(b)
		t.hash.Write([]byte{'\n'})
	}
	t.last = p
	t.lastRaw = b
	return p, nil
}
func (t *tracker) done() bool {
	return t.result.Pages > 0 && (t.last.NextCursor == "" || t.maxPages > 0 && t.result.Pages >= t.maxPages)
}
func (t *tracker) response() (model.Response, error) {
	if t.result.ModelCalls != t.result.Pages {
		return model.Response{}, fmt.Errorf("model/tool sequence diverged")
	}
	t.result.ModelCalls++
	if t.done() {
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
	}
	args := t.arguments()
	return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: fmt.Sprintf("page-%d", t.result.ModelCalls), Name: t.toolName(), Arguments: args})}})}, nil
}

type fake struct{ t *tracker }

func (*fake) ModelID() string { return "pagination-fake" }
func (f *fake) Generate(_ context.Context, r model.Request) (model.Response, error) {
	f.t.mu.Lock()
	defer f.t.mu.Unlock()
	if r.Messages().Len() != 1+2*f.t.result.Pages {
		return model.Response{}, fmt.Errorf("unexpected history length")
	}
	if f.t.result.Pages > 0 {
		results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
		if results.Len() != 1 || results.At(0).HasError() {
			return model.Response{}, fmt.Errorf("missing successful tool result")
		}
		if !equalJSON([]byte(results.At(0).Data().String()), f.t.expectedRaw()) {
			return model.Response{}, fmt.Errorf("tool result mismatch")
		}
	}
	return f.t.response()
}
func (t *tracker) serve(w http.ResponseWriter, r *http.Request) {
	t.mu.Lock()
	defer t.mu.Unlock()
	body, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil || r.Method != "POST" || r.URL.Path != "/responses" {
		http.Error(w, "unexpected request", 400)
		return
	}
	t.result.HTTPRequests++
	t.result.HTTPBytes += int64(len(body))
	var req struct {
		Input []struct {
			Type   string `json:"type"`
			Output string `json:"output"`
		} `json:"input"`
	}
	if err = json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	outputs := 0
	var lastOutput string
	for _, item := range req.Input {
		if item.Type == "function_call_output" {
			outputs++
			lastOutput = item.Output
		}
	}
	if outputs != t.result.Pages {
		http.Error(w, "wrong tool history count", 400)
		return
	}
	if outputs > 0 {
		var envelope struct {
			Data  json.RawMessage `json:"data"`
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal([]byte(lastOutput), &envelope) != nil || (len(envelope.Error) > 0 && string(envelope.Error) != "null") || !equalJSON(envelope.Data, t.expectedRaw()) {
			http.Error(w, "incorrect tool output", 400)
			return
		}
	}
	resp, err := t.response()
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var output []any
	if resp.StopReason == model.Complete {
		output = []any{map[string]any{"type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": "done", "annotations": []any{}}}}}
	} else {
		call := resp.Message.ToolCalls().At(0)
		output = []any{map[string]any{"type": "function_call", "id": call.ID(), "call_id": call.ID(), "name": call.Name(), "arguments": call.Arguments().String(), "status": "completed"}}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"id": fmt.Sprintf("response-%d", t.result.ModelCalls), "status": "completed", "output": output})
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	strategy := flag.String("strategy", "rescan", "rescan, position, live")
	path := flag.String("path", "", "fixture file or directory")
	kind := flag.String("kind", "search", "search, glob, read")
	mode := flag.String("mode", "content", "search mode")
	pattern := flag.String("pattern", "hit", "query pattern")
	limit := flag.Int("limit", 10, "entries per page")
	maxBytes := flag.Int("max-bytes", 65536, "page bytes")
	maxFile := flag.Int64("max-file-bytes", 1048576, "search file bytes")
	pages := flag.Int("pages", 1, "maximum pages; zero drains")
	agents := flag.Int("agents", 1, "concurrent owners")
	driver := flag.String("driver", "direct", "direct, sdk, http")
	idle := flag.Duration("idle", 0, "pause before cleanup")
	flag.Parse()
	if *path == "" || *agents < 1 || *agents > 16 || *pages < 0 || *idle < 0 {
		return errors.New("invalid arguments")
	}
	if *driver != "direct" && *driver != "sdk" && *driver != "http" {
		return errors.New("invalid driver")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	trackers := make([]*tracker, *agents)
	sessions := make([]*sdk.Session, *agents)
	servers := make([]*httptest.Server, *agents)
	defer func() {
		for i, t := range trackers {
			if t != nil {
				t.close()
			}
			if sessions[i] != nil {
				sessions[i].Close(context.Background())
			}
			if servers[i] != nil {
				servers[i].Close()
			}
		}
	}()
	for i := range trackers {
		t := &tracker{engine: pagination.New(*strategy), query: pagination.Query{Kind: *kind, Path: *path, Pattern: *pattern, Mode: *mode, Limit: *limit, MaxBytes: *maxBytes, MaxFileBytes: *maxFile}, maxPages: *pages, hash: sha256.New()}
		trackers[i] = t
		if *strategy == "production" || *strategy == "production-lines" {
			if err := t.configureProduction(*strategy); err != nil {
				return err
			}
		}
		if *driver == "direct" {
			continue
		}
		var err error
		var impl tool.Tool = exampleTool1{Fn: func(c tool.Context, a struct {
			Cursor string `json:"cursor"`
		}) (pagination.Page, error) {
			return t.next(c, a.Cursor)
		}}

		if t.production != nil {
			impl = mainTool1{Spec: t.production.Definition(), Fn: func(c tool.Context, raw json.RawMessage) (json.RawMessage, error) {
				if !equalJSON(raw, t.arguments()) {
					return nil, fmt.Errorf("unexpected production tool arguments")
				}
				_, err := t.next(c, t.last.NextCursor)
				return t.lastRaw, err
			}}
		}
		var m model.Model = &fake{t}
		if *driver == "http" {
			server := httptest.NewServer(http.HandlerFunc(t.serve))
			servers[i] = server
			client, err := openai.NewClient(openai.ClientConfig{Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: server.URL, Credential: credential.Config{Source: credential.None}}}, HTTPClient: server.Client()})
			if err != nil {
				return err
			}
			m, err = client.SelectModel(openai.ModelConfig{Model: "pagination-local"})
			if err != nil {
				return err
			}
		}
		workingDir := ""
		if t.files != nil {
			workingDir = t.files.WorkingDir()
		}
		sessions[i], err = sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, MaxModelCalls: 100002}, Tools: []tool.Tool{impl}}, sdk.SessionConfig{WorkingDir: workingDir})
		if err != nil {
			return err
		}
	}
	before := snap()
	start := time.Now()
	gate := make(chan struct{})
	errs := make(chan error, *agents)
	for i, t := range trackers {
		go func() {
			<-gate
			if *driver == "direct" {
				for {
					if _, err := t.next(ctx, t.last.NextCursor); err != nil {
						errs <- err
						return
					}
					if t.done() {
						break
					}
				}
				errs <- nil
				return
			}
			err := sessions[i].Start("page through fixture")
			if err == nil {
				_, err = sessions[i].Wait(ctx)
			}
			if err == nil && t.result.ModelCalls != t.result.Pages+1 {
				err = errors.New("wrong model call count")
			}
			errs <- err
		}()
	}
	close(gate)
	var runErr error
	for range trackers {
		if err := <-errs; err != nil {
			runErr = errors.Join(runErr, err)
			cancel()
		}
	}
	if runErr != nil {
		return runErr
	}
	elapsed := time.Since(start).Seconds()
	paused := snap()
	var pausedGC *snapshot
	if *idle > 0 {
		runtime.GC()
		value := snap()
		pausedGC = &value
	}
	idleStart := time.Now()
	if *idle > 0 {
		select {
		case <-time.After(*idle):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	afterIdle := snap()
	idleElapsed := time.Since(idleStart).Seconds()
	results := make([]agentResult, *agents)
	for i, t := range trackers {
		if t.production == nil {
			v := t.engine.Stats()
			t.result.Stats = &v
		}
		t.result.Digest = hex.EncodeToString(t.hash.Sum(nil))
		if err := t.close(); err != nil {
			return err
		}
		if t.production == nil {
			v := t.engine.Stats()
			t.result.AfterClose = &v
		}
		results[i] = t.result
		if sessions[i] != nil {
			if err := sessions[i].Close(context.Background()); err != nil {
				return err
			}
			sessions[i] = nil
		}
		if servers[i] != nil {
			servers[i].Close()
			servers[i] = nil
		}
	}
	after := snap()
	runtime.GC()
	released := snap()
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"valid": true, "strategy": *strategy, "driver": *driver, "results": results, "before": before, "paused": paused, "paused_after_gc": pausedGC, "after_idle": afterIdle, "after_close": after, "after_gc": released, "elapsed_seconds": elapsed, "idle_seconds": idleElapsed})
}

const (
	mainTool1Name        = "mainTool1"
	mainTool1Description = "Execute a runtime-configured tool contract."
)

type mainTool1 struct {
	Spec tool.Definition
	Fn   func(tool.Context, json.RawMessage) (json.RawMessage, error)
}

func (t mainTool1) Run(ctx tool.Context, args json.RawMessage) (json.RawMessage, error) {
	if t.Fn == nil {
		return nil, fmt.Errorf("tool %q has no implementation", t.Spec.Name)
	}
	return t.Fn(ctx, args)
}

func (t mainTool1) ConfigureDefinition(d *tool.Definition) { *d = t.Spec }

const (
	exampleTool1Name        = "page"
	exampleTool1Description = "Read the next page"
)

type exampleTool1 struct {
	Fn func(c tool.Context, a struct {
		Cursor string `json:"cursor"`
	}) (pagination.Page, error)
}

func (t exampleTool1) Run(ctx tool.Context, input struct {
	Cursor string `json:"cursor"`
}) (pagination.Page, error) {
	return t.Fn(ctx, input)
}
