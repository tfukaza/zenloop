package resourceprobe_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/experiments/broker/internal/resourceprobe"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func execute(t *testing.T, ctx context.Context, worker *resourceprobe.Worker, cmd resourceprobe.Command) resourceprobe.Reply {
	t.Helper()
	r, err := worker.Execute(ctx, cmd)
	if err != nil {
		t.Fatalf("%s: %v", cmd.Kind, err)
	}
	return r
}

func TestWorkerDeliversAtToolAndTaskBoundaries(t *testing.T) {
	for _, provider := range []string{"openai", "anthropic", "google", "inception"} {
		t.Run(provider, func(t *testing.T) {
			fixture := resourceprobe.NewFixture()
			var mu sync.Mutex
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/responses") || strings.HasSuffix(r.URL.Path, "/messages") || strings.HasSuffix(r.URL.Path, "/interactions") || strings.HasSuffix(r.URL.Path, "/completions") {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						http.Error(w, err.Error(), 500)
						return
					}
					mu.Lock()
					requests = append(requests, string(body))
					mu.Unlock()
					r.Body = io.NopCloser(strings.NewReader(string(body)))
				}
				fixture.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			worker, err := resourceprobe.NewWorker(ctx, resourceprobe.WorkerConfig{Provider: provider, Mode: "embedded", Agents: 2, Fixture: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = worker.Close(context.Background()) })
			ready := worker.Ready()
			if len(ready.Inboxes) != 2 || ready.Inboxes[0] == ready.Inboxes[1] {
				t.Fatalf("session routing: %+v", ready)
			}
			execute(t, ctx, worker, resourceprobe.Command{Kind: "start", Active: 2, Rounds: 2, Block: true})
			execute(t, ctx, worker, resourceprobe.Command{Kind: "wait-blocked"})
			var publications []resourceprobe.Publication
			for _, lane := range []struct {
				name    string
				urgency messaging.Urgency
			}{{"normal", messaging.Normal}, {"urgent", messaging.Urgent}} {
				r := execute(t, ctx, worker, resourceprobe.Command{Kind: "publish", AgentIDs: ready.IDs, Count: 1, Bytes: 1024, Batch: lane.name, Urgency: lane.urgency})
				publications = append(publications, r.Publications...)
			}
			execute(t, ctx, worker, resourceprobe.Command{Kind: "release"})
			result := execute(t, ctx, worker, resourceprobe.Command{Kind: "verify"})
			for _, agent := range result.Agents {
				if agent.Tools != 2 || agent.Messages != 2 || agent.HistoryMessages != 11 || agent.Completions != 3 {
					t.Fatalf("retained execution: %+v", agent)
				}
			}
			stats := fixture.Snapshot(true)
			if len(stats.Errors) != 0 || stats.ToolCalls != 4 || stats.Requests != 10 || len(stats.Observations) != 4 {
				t.Fatalf("fixture evidence: %+v", stats)
			}
			for _, observation := range stats.Observations {
				var publication *resourceprobe.Publication
				for i := range publications {
					if string(publications[i].ID) == observation.MessageID {
						publication = &publications[i]
					}
				}
				if publication == nil || observation.From != publication.From || observation.Queue != string(publication.Queue) || observation.Bytes != 1024 || observation.SeenNS < publication.SentNS {
					t.Fatalf("delivery lost identity/body/time: %+v, publication=%+v", observation, publication)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			for _, identity := range ready.Models {
				firstUrgent, firstNormal := -1, -1
				for i, body := range requests {
					if !strings.Contains(body, identity) {
						continue
					}
					urgent := strings.Index(body, "probe-msg|urgent|0|")
					normal := strings.Index(body, "probe-msg|normal|0|")
					if urgent >= 0 && firstUrgent < 0 {
						firstUrgent = i
						if normal >= 0 || !strings.Contains(body[:urgent], "tool round 0:") {
							t.Fatalf("urgent split tool result or included normal early: %s", body)
						}
					}
					if normal >= 0 && firstNormal < 0 {
						firstNormal = i
					}
				}
				if firstUrgent < 0 || firstNormal <= firstUrgent {
					t.Fatalf("%s delivery boundary: urgent=%d normal=%d", identity, firstUrgent, firstNormal)
				}
			}
		})
	}
}

func TestWorkerChannelFanoutUsesSessionHistories(t *testing.T) {
	fixture := resourceprobe.NewFixture()
	server := httptest.NewServer(fixture)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	worker, err := resourceprobe.NewWorker(ctx, resourceprobe.WorkerConfig{Provider: "openai", Mode: "embedded", Agents: 32, Fixture: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Close(context.Background()) })
	created := execute(t, ctx, worker, resourceprobe.Command{Kind: "create_channel", Name: "phase4-test"}).Channel
	channel := execute(t, ctx, worker, resourceprobe.Command{Kind: "subscribe", Name: "phase4-test"}).Channel
	if created == "" || channel != created {
		t.Fatalf("unexpected channel: created=%q joined=%q", created, channel)
	}
	published := execute(t, ctx, worker, resourceprobe.Command{Kind: "publish", Channel: channel, Count: 2, Bytes: 1024, Batch: "fanout", Urgency: messaging.Normal})
	if len(published.Publications) != 2 {
		t.Fatalf("publications=%+v", published.Publications)
	}
	for _, publication := range published.Publications {
		if publication.Recipients != 32 || publication.Queue != channel {
			t.Fatalf("fanout receipt=%+v", publication)
		}
	}
	if err := fixture.WaitObservations(ctx, 64); err != nil {
		t.Fatal(err)
	}
	result := execute(t, ctx, worker, resourceprobe.Command{Kind: "verify"})
	if len(result.Agents) != 32 {
		t.Fatalf("agents=%d", len(result.Agents))
	}
	for _, agent := range result.Agents {
		if agent.Messages != 2 || agent.Tools != 0 || agent.Completions < 1 {
			t.Fatalf("fanout retained history=%+v", agent)
		}
	}
	stats := fixture.Snapshot(true)
	if len(stats.Errors) != 0 || len(stats.Observations) != 64 || stats.ToolCalls != 0 {
		t.Fatalf("fanout evidence: %+v", stats)
	}
	seen := make(map[string]bool)
	for _, observation := range stats.Observations {
		key := fmt.Sprintf("%s/%d", observation.Model, observation.Sequence)
		if seen[key] || observation.Queue != string(channel) || observation.From != worker.Ready().Sender {
			t.Fatalf("invalid fanout observation: %+v", observation)
		}
		seen[key] = true
	}
}

func TestWorkerCloseCancelsBlockedToolsAndJoins(t *testing.T) {
	fixture := resourceprobe.NewFixture()
	server := httptest.NewServer(fixture)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	worker, err := resourceprobe.NewWorker(ctx, resourceprobe.WorkerConfig{Provider: "openai", Mode: "embedded", Agents: 2, Fixture: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Close(context.Background()) })
	execute(t, ctx, worker, resourceprobe.Command{Kind: "start", Active: 2, Rounds: 2, Block: true})
	execute(t, ctx, worker, resourceprobe.Command{Kind: "wait-blocked"})
	if err := worker.Close(ctx); err != nil || ctx.Err() != nil {
		t.Fatalf("close failed to join blocked work: %v", err)
	}
	if err := worker.Close(ctx); err != nil {
		t.Fatalf("repeated close: %v", err)
	}
}

func TestWorkerRunsExactlyFiftyExchanges(t *testing.T) {
	fixture := resourceprobe.NewFixture()
	server := httptest.NewServer(fixture)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	worker, err := resourceprobe.NewWorker(ctx, resourceprobe.WorkerConfig{Provider: "openai", Mode: "disabled", Agents: 2, Fixture: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Close(context.Background()) })
	execute(t, ctx, worker, resourceprobe.Command{Kind: "start", Active: 1, Rounds: 50})
	result := execute(t, ctx, worker, resourceprobe.Command{Kind: "verify"})
	if len(result.Agents) != 2 {
		t.Fatalf("agents=%d", len(result.Agents))
	}
	active, idle := result.Agents[0], result.Agents[1]
	if active.Tools != 50 || active.Completions != 50 || active.HistoryMessages != 200 || active.Messages != 0 {
		t.Fatalf("active history: %+v", active)
	}
	if idle.Tools != 0 || idle.Completions != 0 || idle.HistoryMessages != 0 || idle.Messages != 0 {
		t.Fatalf("idle agent unexpectedly ran: %+v", idle)
	}
	stats := fixture.Snapshot(true)
	if len(stats.Errors) != 0 || stats.Requests != 100 || stats.ToolCalls != 50 || stats.Completions != 50 || len(stats.Observations) != 0 {
		t.Fatalf("fixture evidence: %+v", stats)
	}
	if result.Stats.HighWaterRSS == 0 || result.Stats.TotalAlloc == 0 {
		t.Fatalf("missing resource evidence: %+v", result.Stats)
	}
}

func TestWorkerRejectsNonlocalAndAmbiguousFixtureURLs(t *testing.T) {
	for _, endpoint := range []string{
		"https://127.0.0.1:8443", "http://127.0.0.1:80@external.invalid",
		"http://localhost.evil:8080", "http://127.0.0.1:80/path",
		"http://127.0.0.1:80?query=x", "http://127.0.0.1:80#fragment",
		"http://127.0.0.1", "http://127.0.0.1:0", "http://127.0.0.1:65536",
	} {
		t.Run(endpoint, func(t *testing.T) {
			worker, err := resourceprobe.NewWorker(t.Context(), resourceprobe.WorkerConfig{Provider: "openai", Mode: "disabled", Agents: 1, Fixture: endpoint})
			if worker != nil {
				_ = worker.Close(context.Background())
			}
			if err == nil {
				t.Fatal("invalid fixture URL accepted")
			}
		})
	}
}

func TestWorkerDoesNotFollowFixtureRedirects(t *testing.T) {
	var followed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	worker, err := resourceprobe.NewWorker(ctx, resourceprobe.WorkerConfig{Provider: "openai", Mode: "disabled", Agents: 1, Fixture: redirect.URL})
	if worker != nil {
		_ = worker.Close(context.Background())
	}
	if err == nil || followed.Load() != 0 {
		t.Fatalf("fixture redirect was followed: err=%v calls=%d", err, followed.Load())
	}
}

func TestWorkerBudgetAllowsRepeatedMessageContinuations(t *testing.T) {
	fixture := resourceprobe.NewFixture()
	completions := make(chan chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := httptest.NewRecorder()
		fixture.ServeHTTP(response, r)
		if response.Code == http.StatusOK && strings.Contains(response.Body.String(), `"done 0"`) {
			release := make(chan struct{})
			select {
			case completions <- release:
			case <-r.Context().Done():
				return
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		for key, values := range response.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	worker, err := resourceprobe.NewWorker(ctx, resourceprobe.WorkerConfig{Provider: "openai", Mode: "embedded", Agents: 1, Fixture: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Close(context.Background()) })
	execute(t, ctx, worker, resourceprobe.Command{Kind: "start", Active: 1, Rounds: 1})
	for i := 0; i < 10; i++ {
		var release chan struct{}
		select {
		case release = <-completions:
		case <-ctx.Done():
			t.Fatalf("completion %d never reached active-task boundary", i)
		}
		if i < 9 {
			execute(t, ctx, worker, resourceprobe.Command{Kind: "publish", AgentIDs: worker.Ready().IDs,
				Count: 1, Bytes: 1024, Batch: "continuations", Offset: i, Urgency: messaging.Normal})
		}
		close(release)
	}
	if err := fixture.WaitObservations(ctx, 9); err != nil {
		t.Fatal(err)
	}
	result := execute(t, ctx, worker, resourceprobe.Command{Kind: "verify"})
	if len(result.Agents) != 1 || result.Agents[0].Tools != 1 || result.Agents[0].Messages != 9 || result.Agents[0].Completions != 10 || result.Agents[0].HistoryMessages != 22 {
		t.Fatalf("active task lost legitimate continuations: %+v", result.Agents)
	}
	stats := fixture.Snapshot(true)
	if len(stats.Errors) != 0 || stats.Requests != 11 || stats.ToolCalls != 1 || stats.Completions != 10 {
		t.Fatalf("continuation evidence: %+v", stats)
	}
}
