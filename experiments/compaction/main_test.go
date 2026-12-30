package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPilotScheduleAndPause(t *testing.T) {
	plan := pilotSchedule()
	if len(plan) != 12 {
		t.Fatalf("got %d pairs, want 12", len(plan))
	}
	counts := map[string]int{}
	compactFirst := 0
	for _, p := range plan {
		counts[p.Workload+"/"+p.Cadence]++
		if p.First == compact {
			compactFirst++
		}
	}
	if len(counts) != 4 || compactFirst != 6 {
		t.Fatalf("unbalanced schedule: %v, compact first %d", counts, compactFirst)
	}
	for cell, n := range counts {
		if n != 3 {
			t.Errorf("%s has %d repeats", cell, n)
		}
	}
	var waits []time.Duration
	now := time.Unix(1, 0)
	clock := runClock{now: func() time.Time { return now }, wait: func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		now = now.Add(d)
		return nil
	}}
	for turn := 1; turn <= 6; turn++ {
		if err := pauseBefore(context.Background(), clock, "pause", turn, now.Add(-45*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if len(waits) != 1 || waits[0] != 315*time.Second {
		t.Fatalf("wrong waits: %v", waits)
	}
}

func TestFixtureRejectsLostRuleAndUnrelatedChanges(t *testing.T) {
	f := newFixture("dependent", 1)
	if strings.Contains(f.Tickets[3].Prompt, "add 17") || !strings.Contains(f.Tickets[0].Prompt, "add 17") {
		t.Fatal("dependent task should name a rule whose value was provided only in task 1")
	}
	dir := t.TempDir()
	if err := f.install(dir); err != nil {
		t.Fatal(err)
	}
	before, err := f.snapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	ticket := f.Tickets[3]
	for _, content := range f.Files {
		if strings.Contains(content, "add 17") || strings.Contains(content, "Banyan") {
			t.Fatal("grading rule leaked into the fixture workspace")
		}
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.grade(dir, ticket, before); err == nil {
		t.Fatal("no edit passed")
	}
	write(ticket.Module, moduleSource(ticket.Module, ticket.Base))
	if err := f.grade(dir, ticket, before); err == nil {
		t.Fatal("edit without the earlier rule passed")
	}
	write(ticket.Module, `package policy
var returnRates = map[string]int{"ground":52,"air":53,"local":32,"fallback":4}`)
	if err := f.grade(dir, ticket, before); err != nil {
		t.Fatal(err)
	}
	write(f.Tickets[0].Module, moduleSource(f.Tickets[0].Module, ticket.Expected))
	if err := f.grade(dir, ticket, before); err == nil {
		t.Fatal("unrelated edit passed")
	}
}

func TestScriptedAnthropicSessions(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "fixture-key-must-not-reach-loopback")
	for _, arm := range []string{continuous, compact} {
		t.Run(arm, func(t *testing.T) {
			rows, spent, err := qualifyArm(t.Context(), newFixture("dependent", 1), arm)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != taskCount {
				t.Fatalf("got %d rows, want %d", len(rows), taskCount)
			}
			for i, got := range rows {
				turn := i + 1
				if !got.Passed || got.Primary.Requests != 3 || got.Primary.InputTokens != 10500 || got.Primary.CacheReadTokens != 5200 || got.Primary.CacheWriteTokens != 4900 || got.Primary.UncachedTokens != 400 || got.Primary.OutputTokens != 33 || math.Abs(got.Primary.CostUSD-0.0139) > 1e-10 {
					t.Fatalf("task %d: %+v", turn, got)
				}
				wantSummary := 0
				if arm == compact && turn > 1 {
					wantSummary = 1
				}
				if got.Summary.Requests != wantSummary || got.Compacted != (wantSummary == 1) || got.SDKUsage.InputTokens != int64(10500+3000*wantSummary) || got.Summary.OutputTokens != int64(37*wantSummary) || math.Abs(got.Summary.CostUSD-float64(wantSummary)*0.00662) > 1e-10 {
					t.Errorf("incorrect treatment or auxiliary accounting on task %d: %+v", turn, got)
				}
			}
			wantSpend := 6 * 0.0139
			if arm == compact {
				wantSpend += 5 * 0.00662
			}
			if math.Abs(spent-wantSpend) > 1e-10 {
				t.Errorf("accounting got $%f, want $%f", spent, wantSpend)
			}
		})
	}
}

func TestAccountingStopsOnUnknownUsageAndDeniesUnfundedRequests(t *testing.T) {
	for _, tc := range []struct {
		name        string
		budget      float64
		generations int
	}{
		{name: "unknown output counter", budget: 1, generations: 1},
		{name: "unfunded", budget: 0.001, generations: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var generations atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/messages/count_tokens" {
					fmt.Fprint(w, `{"input_tokens":1000}`)
					return
				}
				generations.Add(1)
				writeScriptedMessage(w, map[string]any{"type": "text", "text": "Done"}, "end_turn", `{"input_tokens":100,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`)
			}))
			defer server.Close()
			observer := newMeter(tc.budget, io.Discard)
			run, err := newTrial(context.Background(), server.URL, observer, newFixture("independent", 1), continuous, "offline-prefix", t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer run.close(context.Background())
			result, err := run.task(context.Background(), 1)
			if err == nil || result.Passed || observer.stopped == nil || generations.Load() != int64(tc.generations) {
				t.Fatalf("failure not propagated: %+v, %v, stopped %v, %d generations", result, err, observer.stopped, generations.Load())
			}
			if (observer.reservedUnknown > 0) != (tc.generations == 1) {
				t.Fatalf("incorrect unknown reservation: %f", observer.reservedUnknown)
			}
		})
	}
}

func TestReportKeepsFailuresAndDistinguishesIncompletePairs(t *testing.T) {
	rows := func(n int, cost float64, pass bool) []taskResult {
		out := make([]taskResult, n)
		for i := range out {
			out[i] = taskResult{Turn: i + 1, Passed: pass, Primary: phase{CostUSD: cost}}
		}
		return out
	}
	complete := pairResult{Pair: pair{Workload: "dependent", Cadence: "warm"}, Arms: map[string][]taskResult{
		continuous: rows(6, 0.02, true), compact: rows(6, 0.01, true),
	}}
	complete.Arms[compact][2].Passed = false
	complete.Arms[compact][2].Summary.CostUSD = 0.01
	incomplete := pairResult{Pair: pair{Workload: "dependent", Cadence: "pause"}, Arms: map[string][]taskResult{
		continuous: rows(4, 0.02, true), compact: rows(3, 0.01, true),
	}}
	report := buildReport([]pairResult{complete, incomplete})
	if len(report.Cells) != 2 || report.Pairs[0].FirstCheaperTurn == nil || *report.Pairs[0].FirstCheaperTurn != 1 || report.Pairs[1].FirstCheaperTurn != nil || report.Pairs[1].Complete {
		t.Fatalf("incorrect pairing: %+v", report)
	}
	totals := report.Cells["dependent/warm"].Arms[compact]
	if totals.Passed != 5 || math.Abs(totals.CostUSD-0.07) > 1e-10 || totals.CostPerSuccessUSD == nil || math.Abs(*totals.CostPerSuccessUSD-0.014) > 1e-10 {
		t.Fatalf("failed task spend was lost: %+v", totals)
	}
}

func TestReportLeavesUnknownPairsUncompared(t *testing.T) {
	control := make([]taskResult, taskCount)
	treatment := make([]taskResult, taskCount)
	for i := range control {
		control[i] = taskResult{Turn: i + 1, Passed: true, Primary: phase{CostUSD: 0.02}}
		treatment[i] = taskResult{Turn: i + 1, Primary: phase{CostUSD: 0.01}}
	}
	treatment[taskCount-1].Summary = phase{UnknownUsage: 1, ReservedUnknown: 0.03}
	report := buildReport([]pairResult{{Pair: pair{Workload: "dependent", Cadence: "warm"}, Arms: map[string][]taskResult{continuous: control, compact: treatment}}})
	if comparison := report.Pairs[0]; comparison.Complete || comparison.FirstCheaperTurn != nil {
		t.Fatalf("unknown pair was compared: %+v", comparison)
	}
	totals := report.Cells["dependent/warm"].Arms[compact]
	if totals.Attempts != taskCount || totals.CostPerSuccessUSD != nil || totals.UnknownUsage != 1 || totals.ReservedUnknown != 0.03 {
		t.Fatalf("incorrect totals for failed arm: %+v", totals)
	}
}
