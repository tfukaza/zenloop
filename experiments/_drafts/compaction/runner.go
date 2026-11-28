package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

const (
	continuous      = "continuous"
	compact         = "compact"
	maxOutputTokens = 2048
	maxInputTokens  = 40000
)

type pair struct {
	Workload, Cadence string
	Repeat            int
	First             string
}
type result struct {
	pair
	Arms map[string][]taskResult
}
type taskResult struct {
	Turn             int
	Passed           bool
	Error            string
	Primary, Summary phase
	Compacted        bool
	SDKUsage         model.Usage
	Seconds          float64
}

func pilotSchedule() []pair {
	var out []pair
	i := 0
	for _, workload := range []string{"independent", "dependent"} {
		for _, cadence := range []string{"warm", "pause"} {
			for repeat := 1; repeat <= 3; repeat++ {
				first := continuous
				if i%2 == 1 {
					first = compact
				}
				out = append(out, pair{workload, cadence, repeat, first})
				i++
			}
		}
	}
	return out
}

type trial struct {
	session *sdk.Session
	fixture fixture
	dir     string
	meter   *meter
	models  map[string]*meteredModel
	policy  string
	paused  bool
}

func newTrial(ctx context.Context, endpoint string, meter *meter, fixture fixture, policy, namespace, dir string) (*trial, error) {
	client, err := anthropic.NewClient(anthropic.ClientConfig{Connection: provider.EnvironmentConnection(), HTTPClient: &http.Client{Transport: captureTransport{base: http.DefaultTransport}}})
	if err != nil {
		return nil, err
	}
	inner, err := client.SelectModel(anthropic.ModelConfig{Model: modelID, MaxOutputTokens: maxOutputTokens, Options: anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "between_tools"}, CacheControl: &anthropic.CacheOptions{Type: "ephemeral", TTL: "5m"}, ServiceTier: "standard_only"}})
	if err != nil {
		return nil, err
	}
	primary := &meteredModel{Model: inner, meter: meter, namespace: namespace, purpose: "primary"}
	summary := &meteredModel{Model: inner, meter: meter, namespace: namespace, purpose: "compaction"}
	primary.startTurn(1)
	summary.startTurn(1)
	var compactor sdk.ManageContextCallback
	if policy == compact {
		c, e := newCompactor(summary)
		if e != nil {
			return nil, e
		}
		compactor = func(cxt sdk.ContextManagementContext) error {
			if cxt.TaskID != "" && cxt.ModelCall == 1 {
				return c.Compact(cxt)
			}
			return nil
		}
	}
	callbacks := sdk.AgentCallbacks{ManageContext: compactor}
	prompt := "Implement the supplied routing rate tickets in the existing Go modules. Use the file and CSV tools to inspect the selected release manifest, update only the named Go file, preserve existing fallback entries, and return the rate table. Every ticket requires actual file edits."
	agent := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: primary, SystemPrompt: prompt, MaxModelCalls: maxPrimaryCalls, MaxConcurrentTools: 1}, Tools: []tool.Tool{fixtureRead{fixture: fixture}, fixtureEdit{fixture: fixture}}, Callbacks: callbacks}
	sess, err := sdk.NewSession(ctx, agent, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		return nil, err
	}
	return &trial{sess, fixture, dir, meter, map[string]*meteredModel{"primary": primary, "summary": summary}, policy, false}, nil
}
func newCompactor(m model.Model) (*compactor, error) { return makeCompactor(m) }
func (t *trial) close(ctx context.Context) error     { return t.session.Close(ctx) }
func (t *trial) task(ctx context.Context, turn int) (taskResult, error) {
	m := t.models["primary"]
	m.startTurn(turn)
	t.models["summary"].startTurn(turn)
	ticket := t.fixture.Tickets[turn-1]
	before, err := t.fixture.snapshot(t.dir)
	if err != nil {
		return taskResult{}, err
	}
	start := time.Now()
	err = t.session.Start(ticket.Prompt)
	var got sdk.TaskResult
	if err == nil {
		wait, cancel := context.WithTimeout(ctx, 3*time.Minute)
		got, err = t.session.Wait(wait)
		cancel()
	}
	out := taskResult{Turn: turn, Error: errorString(err), Seconds: time.Since(start).Seconds(), SDKUsage: got.Usage}
	out.Passed = err == nil && t.fixture.grade(t.dir, ticket, before) == nil
	out.Primary = m.usage
	out.Summary = t.models["summary"].usage
	out.Compacted = out.Summary.Requests > 0
	return out, err
}
func qualifyRun() error { return runQualification() }
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	qual := flag.Bool("qualify", false, "run scripted HTTP qualification")
	live := flag.Bool("live", false, "authorize paid requests within budget")
	policy := flag.String("policy", continuous, "continuous or compact")
	workload := flag.String("workload", "independent", "independent or dependent")
	cadence := flag.String("cadence", "warm", "warm or pause")
	repeat := flag.Int("repeat", 1, "paired repetition index")
	first := flag.String("first", continuous, "first arm for schedule order")
	pricingPath := flag.String("pricing", "", "frozen prices JSON")
	budget := flag.Float64("budget-usd", 0, "dollar cap across this process")
	output := flag.String("output", "", "evidence JSONL output")
	endpoint := flag.String("endpoint", "", "test Messages API endpoint")
	flag.Parse()
	if *qual {
		return qualifyRun()
	}
	if !*live || os.Getenv("ZENLOOP_LIVE_TESTS") != "1" {
		return errors.New("live inference requires --live and ZENLOOP_LIVE_TESTS=1")
	}
	if *policy != continuous && *policy != compact {
		return errors.New("invalid policy")
	}
	if *workload != "independent" && *workload != "dependent" {
		return errors.New("invalid workload")
	}
	if *cadence != "warm" && *cadence != "pause" {
		return errors.New("invalid cadence")
	}
	if *first != continuous && *first != compact {
		return errors.New("invalid order")
	}
	if *output == "" || *pricingPath == "" || *budget <= 0 {
		return errors.New("pricing, output and positive budget required")
	}
	p, e := readPricing(*pricingPath)
	if e != nil {
		return e
	}
	out, e := os.OpenFile(*output, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer out.Close()
	m := newMeter(*budget, out)
	fx := newFixture(*workload, *repeat)
	hash, e := fx.digest()
	if e != nil {
		return e
	}
	m.record(map[string]any{"kind": "manifest", "model": modelID, "fixture_sha256": hash, "pricing": prices, "policy": *policy, "workload": *workload, "cadence": *cadence, "repeat": *repeat, "revision": revision(), "dirty": dirty()})
	dir, e := os.MkdirTemp("", "compaction-bench-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(dir)
	if e = fx.install(dir); e != nil {
		return e
	}
	ctx := context.Background()
	if *endpoint != "" {
		_ = provider.ConnectionConfig{}
	}
	t, e := newTrial(ctx, "", m, fx, *policy, "compaction-"+*workload+"-"+*cadence+fmt.Sprint(*repeat), dir)
	if e != nil {
		return e
	}
	defer t.close(ctx)
	for i := 1; i <= taskCount; i++ {
		if i == 4 && *cadence == "pause" {
			if e = pauseBefore(ctx, realClock{}, *cadence, i, time.Now()); e != nil {
				return e
			}
		}
		r, err := t.task(ctx, i)
		if err != nil && r.Error == "" {
			r.Error = err.Error()
		}
		if e = m.record(map[string]any{"kind": "task", "task": r, "spent_usd": m.spent}); e != nil {
			return e
		}
		if err != nil || m.stopped != nil {
			break
		}
	}
	return m.stopped
}
func readPricing(path string) (pricing, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return pricing{}, e
	}
	var p pricing
	if e = json.Unmarshal(b, &p); e != nil {
		return p, e
	}
	if p.Currency != "USD" || p.Uncached <= 0 || p.Output <= 0 {
		return p, errors.New("invalid frozen prices")
	}
	prices = p
	return p, nil
}
func revision() string { out, _ := execGit("rev-parse", "HEAD"); return out }
func dirty() bool      { out, _ := execGit("status", "--short"); return strings.TrimSpace(out) != "" }
func execGit(args ...string) (string, error) {
	b, e := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(b)), e
}

var _ = filepath.Separator
