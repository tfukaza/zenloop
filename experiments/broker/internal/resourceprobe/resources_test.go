package resourceprobe_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/experiments/broker/internal/resourceprobe"
)

func TestResourceFakeGrowthAndLogicalLedger(t *testing.T) {
	for _, withCompaction := range []bool{false, true} {
		t.Run(fmt.Sprintf("compaction=%t", withCompaction), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			worker, err := resourceprobe.NewWorker(ctx, resourceprobe.WorkerConfig{Compaction: withCompaction, Provider: "fake", Mode: "disabled", Agents: 1, ToolBytes: 65536})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = worker.Close(context.Background()) })
			for _, step := range []struct{ batch, total int }{{16, 16}, {48, 64}, {192, 256}} {
				execute(t, ctx, worker, resourceprobe.Command{Kind: "start", Active: 1, Rounds: step.batch})
				r := execute(t, ctx, worker, resourceprobe.Command{Kind: "wait"})
				expectedChecks := uint64(0)
				if withCompaction {
					expectedChecks = uint64(step.total * 2)
				}
				if r.Ledger.ContextChecks != expectedChecks {
					t.Fatalf("context checks=%d expected%d", r.Ledger.ContextChecks, expectedChecks)
				}
				if r.Ledger.Rounds != uint64(step.total) || r.Ledger.ToolTextBytes != uint64(step.total*65536) || r.Ledger.ModelCalls != uint64(step.total*2) || r.Ledger.ReplayBlobBytes != 0 || r.Stats.HTTP.Provider.Requests != 0 || len(r.Agents) != 0 {
					t.Fatalf("checkpoint %+v", r)
				}
			}
			r := execute(t, ctx, worker, resourceprobe.Command{Kind: "verify"})
			if len(r.Agents) != 1 || r.Agents[0].HistoryMessages != 1024 || r.Agents[0].Tools != 256 {
				t.Fatalf("history %+v", r.Agents)
			}
			if _, err = worker.Execute(ctx, resourceprobe.Command{Kind: "start", Active: 1, Rounds: 1}); err == nil {
				t.Fatal("accepted round257")
			}
		})
	}
}

func TestResourceNativeBarriersAndIndependentHTTPCounts(t *testing.T) {
	for _, provider := range []string{"openai", "anthropic", "google", "inception"} {
		t.Run(provider, func(t *testing.T) {
			f := resourceprobe.NewFixture()
			server := httptest.NewUnstartedServer(f)
			server.Config.ConnState = f.ConnState
			server.Start()
			t.Cleanup(server.Close)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			worker, err := resourceprobe.NewWorker(ctx, resourceprobe.WorkerConfig{Provider: provider, Mode: "disabled", Agents: 2, Fixture: server.URL, ToolBytes: 65536, ReplayBytes: 1024})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = worker.Close(context.Background()) })
			for range 2 {
				execute(t, ctx, worker, resourceprobe.Command{Kind: "start", Active: 2, Rounds: 1, Block: true, BlockRequest: true})
				execute(t, ctx, worker, resourceprobe.Command{Kind: "wait-request-blocked"})
				before := f.Snapshot(false)
				execute(t, ctx, worker, resourceprobe.Command{Kind: "release-request"})
				blocked := execute(t, ctx, worker, resourceprobe.Command{Kind: "wait-blocked"})
				if blocked.Ledger.ToolCalls != uint64(before.ToolCalls) {
					t.Fatalf("tool barrier executed tools: %+v", blocked.Ledger)
				}
				execute(t, ctx, worker, resourceprobe.Command{Kind: "release"})
				execute(t, ctx, worker, resourceprobe.Command{Kind: "wait"})
			}
			result := execute(t, ctx, worker, resourceprobe.Command{Kind: "verify"})
			stats := f.Snapshot(true)
			if len(stats.Errors) != 0 || stats.Requests != 8 || stats.ToolCalls != 4 || stats.Completions != 4 {
				t.Fatalf("fixture %+v", stats)
			}
			if result.Stats.HTTP.Provider != stats.Traffic.Provider || result.Stats.HTTP.Control != stats.Traffic.Control {
				t.Fatalf("worker %+v fixture %+v", result.Stats.HTTP, stats.Traffic)
			}
			if result.Ledger.ToolTextBytes != 4*65536 || result.Ledger.ToolJSONBytes != 4*(65536+11) || result.Ledger.ReplayBlobBytes != 4096 || result.Ledger.PromptBytes != 52 || result.Ledger.ToolArgumentBytes != 44 || result.Ledger.AssistantTextBytes != 24 {
				t.Fatalf("ledger %+v", result.Ledger)
			}
			if stats.Connections < 1 || stats.Connections > 2 || stats.Traffic.Provider.RequestBytes == 0 || stats.Traffic.Provider.ResponseBytes == 0 {
				t.Fatalf("traffic %+v", stats)
			}
		})
	}
}

func TestResourceEachNativeFixtureRejectsCorruptSignature(t *testing.T) {
	for _, provider := range []string{"openai", "anthropic", "google", "inception"} {
		t.Run(provider, func(t *testing.T) {
			f := resourceprobe.NewFixture()
			var mutated atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/register" {
					b, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
						return
					}
					if bytes.Contains(b, []byte(strings.Repeat("s", 1024))) {
						b = bytes.Replace(b, []byte(strings.Repeat("s", 1024)), []byte(strings.Repeat("s", 1023)+"t"), 1)
						mutated.Store(true)
					}
					r.Body = io.NopCloser(bytes.NewReader(b))
				}
				f.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			worker, err := resourceprobe.NewWorker(t.Context(), resourceprobe.WorkerConfig{Provider: provider, Mode: "disabled", Agents: 1, Fixture: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = worker.Close(context.Background()) })
			execute(t, t.Context(), worker, resourceprobe.Command{Kind: "start", Active: 1, Rounds: 1})
			if _, err = worker.Execute(t.Context(), resourceprobe.Command{Kind: "wait"}); err == nil || !mutated.Load() || len(f.Snapshot(false).Errors) == 0 {
				t.Fatalf("accepted corrupt replay err=%v mutated=%v", err, mutated.Load())
			}
		})
	}
}

func TestResourceFileToolTranscriptsAndDiagnostics(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input")
	if err := os.WriteFile(input, []byte(strings.Repeat("x", 4096)), 0600); err != nil {
		t.Fatal(err)
	}
	worker, err := resourceprobe.NewWorker(t.Context(), resourceprobe.WorkerConfig{Provider: "fake", Mode: "disabled", Agents: 1, FileTool: input, Events: filepath.Join(dir, "events.jsonl"), Trace: filepath.Join(dir, "trace.out"), ProfileDir: filepath.Join(dir, "profiles"), TranscriptDir: filepath.Join(dir, "transcripts")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Close(context.Background()) })
	execute(t, t.Context(), worker, resourceprobe.Command{Kind: "start", Active: 1, Rounds: 2})
	r := execute(t, t.Context(), worker, resourceprobe.Command{Kind: "wait"})
	if r.Ledger.FileReads != 2 || r.Ledger.FileReadBytes != 8192 || r.Ledger.PromptBytes != 26 || r.Ledger.ToolArgumentBytes != 22 || r.Ledger.AssistantTextBytes != 12 {
		t.Fatalf("fileledger %+v", r.Ledger)
	}
	execute(t, t.Context(), worker, resourceprobe.Command{Kind: "checkpoint", Name: "retained"})
	afterGC := execute(t, t.Context(), worker, resourceprobe.Command{Kind: "retained-gc"})
	if afterGC.Stats.NumGC <= r.Stats.NumGC {
		t.Fatal("diagnostic GC did not run")
	}
	execute(t, t.Context(), worker, resourceprobe.Command{Kind: "release-sessions"})
	execute(t, t.Context(), worker, resourceprobe.Command{Kind: "after-release-gc"})
	if err := worker.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"trace.out", "profiles/cpu.pprof", "profiles/retained-heap.pprof", "profiles/retained-gc-heap.pprof", "profiles/after-release-gc-heap.pprof"} {
		stat, err := os.Stat(filepath.Join(dir, name))
		if err != nil || stat.Size() == 0 {
			t.Fatalf("artifact %s: %v", name, err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(b), []byte("\n"))
	if len(lines) < 6 {
		t.Fatalf("events %s", b)
	}
	counts := map[string]int{}
	toolIDs := map[string]int{}
	taskStarts, taskEnds := map[string]int{}, map[string]int{}
	for _, line := range lines {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(line, &fields); err != nil {
			t.Fatal(err)
		}
		var phase, toolID string
		_ = json.Unmarshal(fields["phase"], &phase)
		_ = json.Unmarshal(fields["tool_call_id"], &toolID)
		counts[phase]++
		if phase == "task_start" || phase == "task_end" {
			var agent, id string
			_ = json.Unmarshal(fields["agent"], &agent)
			_ = json.Unmarshal(fields["task_id"], &id)
			if agent == "" || id == "" {
				t.Fatal("missing task identity")
			}
			if phase == "task_start" {
				taskStarts[agent+id]++
			} else {
				taskEnds[agent+id]++
			}
		}
		if strings.HasPrefix(phase, "tool_") {
			if toolID == "" {
				t.Fatal("missing tool ID")
			}
			toolIDs[toolID]++
		}
		if strings.HasSuffix(phase, "_end") {
			var duration int64
			_ = json.Unmarshal(fields["duration_ns"], &duration)
			if duration <= 0 {
				t.Fatal("missing operation duration")
			}
		}

		allowed := map[string]bool{"phase": true, "time_ns": true, "ledger": true, "failed": true, "agent": true, "task_id": true, "tool_call_id": true, "duration_ns": true}
		for key := range fields {
			if !allowed[key] {
				t.Fatalf("unexpected event field %s", key)
			}
		}
		var ledger map[string]uint64
		if err := json.Unmarshal(fields["ledger"], &ledger); err != nil {
			t.Fatal(err)
		}
		if fields["phase"] == nil || fields["time_ns"] == nil || fields["ledger"] == nil || fields["failed"] == nil {
			t.Fatalf("unexpected event fields %s", line)
		}
	}
	for phase, want := range map[string]int{"model_start": 4, "model_end": 4, "tool_start": 2, "tool_end": 2, "task_start": 2, "task_end": 2} {
		if counts[phase] != want {
			t.Fatalf("%s count=%d", phase, counts[phase])
		}
	}
	for id, n := range toolIDs {
		if n != 2 {
			t.Fatalf("unmatched tool %s: %d", id, n)
		}
	}
	if len(taskStarts) != 2 || len(taskEnds) != 2 {
		t.Fatal("missing task pairs")
	}
	for id, n := range taskStarts {
		if n != 1 || taskEnds[id] != 1 {
			t.Fatalf("unmatched task %s", id)
		}
	}
	var transcriptBytes int64
	if err := filepath.Walk(filepath.Join(dir, "transcripts"), func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			transcriptBytes += info.Size()
		}
		return nil
	}); err != nil || transcriptBytes == 0 {
		t.Fatalf("transcript bytes=%d err=%v", transcriptBytes, err)
	}
}

func TestResourceFixtureCountsRejectedBodiesSeparately(t *testing.T) {
	f := resourceprobe.NewFixture()
	for _, path := range []string{"/wrong", "/register"} {
		response := requestFixture(f, http.MethodPost, path, "abc", "")
		stats := f.Snapshot(false)
		counter := stats.Traffic.Provider
		if path == "/register" {
			counter = stats.Traffic.Control
		}
		if counter.Requests != 1 || counter.RequestBytes != 3 || counter.ResponseBytes != uint64(response.Body.Len()) || counter.Failures != 1 {
			t.Fatalf("%s counters %+v", path, counter)
		}
	}
}

func TestResourcePrimaryRejectsDiagnosticGCAndClosesBlockedRequests(t *testing.T) {
	f := resourceprobe.NewFixture()
	server := httptest.NewServer(f)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	w, err := resourceprobe.NewWorker(ctx, resourceprobe.WorkerConfig{Provider: "openai", Mode: "disabled", Agents: 2, Fixture: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close(context.Background()) })
	for _, kind := range []string{"checkpoint", "retained-gc", "after-release-gc"} {
		if _, err = w.Execute(ctx, resourceprobe.Command{Kind: kind}); err == nil {
			t.Fatalf("primary accepted %s", kind)
		}
	}
	execute(t, ctx, w, resourceprobe.Command{Kind: "start", Active: 2, Rounds: 1, BlockRequest: true})
	execute(t, ctx, w, resourceprobe.Command{Kind: "wait-request-blocked"})
	if f.Snapshot(false).Requests != 0 {
		t.Fatal("request sent before release")
	}
	if err = w.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestResourceProfilesAtActiveBarriersAndCancellationEvents(t *testing.T) {
	dir := t.TempDir()
	f := resourceprobe.NewFixture()
	server := httptest.NewServer(f)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	w, err := resourceprobe.NewWorker(ctx, resourceprobe.WorkerConfig{Provider: "openai", Mode: "disabled", Agents: 1, Fixture: server.URL, ProfileDir: dir, Events: filepath.Join(dir, "events.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close(context.Background()) })
	execute(t, ctx, w, resourceprobe.Command{Kind: "start", Active: 1, Rounds: 1, Block: true, BlockRequest: true})
	execute(t, ctx, w, resourceprobe.Command{Kind: "wait-request-blocked"})
	execute(t, ctx, w, resourceprobe.Command{Kind: "checkpoint", Name: "request"})
	if _, err = w.Execute(ctx, resourceprobe.Command{Kind: "retained-gc"}); err == nil {
		t.Fatal("forced collection allowed during request")
	}
	execute(t, ctx, w, resourceprobe.Command{Kind: "release-request"})
	execute(t, ctx, w, resourceprobe.Command{Kind: "wait-blocked"})
	execute(t, ctx, w, resourceprobe.Command{Kind: "checkpoint", Name: "tool"})
	execute(t, ctx, w, resourceprobe.Command{Kind: "release"})
	execute(t, ctx, w, resourceprobe.Command{Kind: "wait"})
	execute(t, ctx, w, resourceprobe.Command{Kind: "start", Active: 1, Rounds: 1, Block: true})
	execute(t, ctx, w, resourceprobe.Command{Kind: "wait-blocked"})
	if err = w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"request", "tool"} {
		file, err := os.Open(filepath.Join(dir, phase+"-heap.pprof"))
		if err != nil {
			t.Fatal(err)
		}
		reader, err := gzip.NewReader(file)
		if err != nil {
			file.Close()
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		reader.Close()
		file.Close()
		if err != nil || len(data) == 0 {
			t.Fatalf("profile %s: %v", phase, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	starts, ends := map[string]int{}, map[string]int{}
	failed := 0
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var e struct {
			Phase, Agent string
			ToolID       string `json:"tool_call_id"`
			Failed       bool
		}
		if err = json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		if e.Phase == "tool_start" {
			starts[e.Agent+e.ToolID]++
		}
		if e.Phase == "tool_end" {
			ends[e.Agent+e.ToolID]++
			if e.Failed {
				failed++
			}
		}
	}
	if failed != 1 || len(starts) != 2 {
		t.Fatalf("canceled tool failed=%d starts=%v", failed, starts)
	}
	for id, n := range starts {
		if n != 1 || ends[id] != 1 {
			t.Fatalf("unmatched diagnostic tool %s", id)
		}
	}
}

func TestResourceFileReadFailuresHaveHonestCounters(t *testing.T) {
	for _, content := range []string{"missing", "bad"} {
		t.Run(content, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "input")
			if content == "bad" {
				if err := os.WriteFile(path, []byte("bad"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			w, err := resourceprobe.NewWorker(t.Context(), resourceprobe.WorkerConfig{Provider: "fake", Mode: "disabled", Agents: 1, FileTool: path})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = w.Close(context.Background()) })
			execute(t, t.Context(), w, resourceprobe.Command{Kind: "start", Active: 1, Rounds: 1})
			result, err := w.Execute(t.Context(), resourceprobe.Command{Kind: "wait"})
			if err == nil {
				t.Fatal("bad file accepted")
			}
			if result.Ledger.FileReadAttempts != 1 || result.Ledger.ToolCalls != 0 || result.Ledger.ToolTextBytes != 0 {
				t.Fatalf("failed tool %+v", result.Ledger)
			}
			wantReads, wantBytes := uint64(0), uint64(0)
			if content == "bad" {
				wantReads, wantBytes = 1, 3
			}
			if result.Ledger.FileReads != wantReads || result.Ledger.FileReadBytes != wantBytes {
				t.Fatalf("file counters %+v", result.Ledger)
			}
		})
	}
}
func TestResourceRejectsInvalidConfigurationAndStarts(t *testing.T) {
	for _, cfg := range []resourceprobe.WorkerConfig{{Provider: "fake", Mode: "disabled", Agents: 33}, {Provider: "fake", Mode: "disabled", Agents: 1, ToolBytes: 123}, {Provider: "fake", Mode: "disabled", Agents: 1, ReplayBytes: -1}} {
		if w, err := resourceprobe.NewWorker(t.Context(), cfg); err == nil {
			w.Close(context.Background())
			t.Fatalf("accepted %+v", cfg)
		}
	}
	w, err := resourceprobe.NewWorker(t.Context(), resourceprobe.WorkerConfig{Provider: "fake", Mode: "disabled", Agents: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close(context.Background()) })
	execute(t, t.Context(), w, resourceprobe.Command{Kind: "start", Active: 1, Rounds: 1, Block: true})
	execute(t, t.Context(), w, resourceprobe.Command{Kind: "wait-blocked"})
	if _, err = w.Execute(t.Context(), resourceprobe.Command{Kind: "start", Active: 1, Rounds: 1}); err == nil {
		t.Fatal("accepted busy start")
	}
	execute(t, t.Context(), w, resourceprobe.Command{Kind: "release"})
	execute(t, t.Context(), w, resourceprobe.Command{Kind: "wait"})
	for _, c := range []resourceprobe.Command{{Kind: "start", Active: 2, Rounds: 1}, {Kind: "start", Active: 1, Rounds: -1}} {
		if _, err = w.Execute(t.Context(), c); err == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
}
