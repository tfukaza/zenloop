package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/compaction"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
)

const (
	continuous = "continuous"
	compact    = "compact"
)

type pair struct {
	Workload, Cadence string
	Repeat            int
	First             string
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
	session          *sdk.Session
	fixture          fixture
	dir              string
	primary, summary *meteredModel
}

func newTrial(ctx context.Context, endpoint string, meter *meter, fixture fixture, policy, namespace, dir string) (*trial, error) {
	connection := provider.EnvironmentConnection()
	if endpoint != "" {
		origin, err := url.Parse(endpoint)
		if err != nil {
			return nil, fmt.Errorf("invalid qualification endpoint: %w", err)
		}
		host, err := netip.ParseAddr(origin.Hostname())
		if err != nil || !host.IsLoopback() {
			return nil, errors.New("qualification requires a loopback endpoint")
		}
		connection = provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: endpoint, Credential: credential.Config{Source: credential.None}}}
	}
	client, err := anthropic.NewClient(anthropic.ClientConfig{
		Connection: connection,
		HTTPClient: &http.Client{Transport: captureTransport{base: http.DefaultTransport}},
	})
	if err != nil {
		return nil, err
	}
	inner, err := client.SelectModel(anthropic.ModelConfig{Model: modelID, MaxOutputTokens: maxOutputTokens, Options: anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "between_tools"}, CacheControl: &anthropic.CacheOptions{Type: "ephemeral", TTL: "5m"}, ServiceTier: "standard_only"}})
	if err != nil {
		return nil, err
	}
	native, ok := inner.(*anthropic.Model)
	if !ok {
		return nil, fmt.Errorf("expected a native Anthropic model, got %T", inner)
	}
	primary := &meteredModel{Model: native, meter: meter, namespace: namespace, purpose: "primary"}
	summary := &meteredModel{Model: native, meter: meter, namespace: namespace, purpose: "compaction"}
	var callbacks sdk.AgentCallbacks
	if policy == compact {
		cfg := compaction.Config{
			InputWindowTokens: maxInputTokens, TargetTokens: 28000, KeepRecentMessages: 6,
			SummaryTokens: maxOutputTokens, MaxSummaryCalls: maxSummaryCalls,
			Model: summary, SummaryInputWindowTokens: maxInputTokens,
		}
		if endpoint != "" {
			cfg.InputWindowTokens, cfg.TargetTokens, cfg.KeepRecentMessages, cfg.SummaryTokens = 4000, 3000, 1, 512
		}
		c, err := compaction.New(cfg)
		if err != nil {
			return nil, err
		}
		callbacks.ManageContext = func(ctx sdk.ContextManagementContext) error {
			if ctx.ModelCall == 1 {
				return c.Compact(ctx)
			}
			return nil
		}
	}
	prompt := "Session " + namespace + ". Implement the supplied routing rate tickets in the existing Go modules. Use the file and CSV tools to inspect the selected release manifest, update only the named Go file, preserve existing fallback entries, and return the rate table. Every ticket requires actual file edits."
	agent := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: primary, SystemPrompt: prompt, MaxModelCalls: maxPrimaryCalls, MaxConcurrentTools: 1}, Tools: fixture.tools(namespace), Callbacks: callbacks}
	if err := fixture.install(dir); err != nil {
		return nil, err
	}
	session, err := sdk.NewSession(ctx, agent, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		return nil, err
	}
	return &trial{session: session, fixture: fixture, dir: dir, primary: primary, summary: summary}, nil
}

func (t *trial) close(ctx context.Context) error {
	return t.session.Close(ctx)
}

func (t *trial) task(ctx context.Context, turn int) (taskResult, error) {
	t.primary.startTurn(turn)
	t.summary.startTurn(turn)
	ticket := t.fixture.Tickets[turn-1]
	start := time.Now()
	out := taskResult{Turn: turn}
	before, err := t.fixture.snapshot(t.dir)
	if err == nil {
		var task *sdk.Task
		task, err = t.session.StartAssignment(ticket.Prompt)
		if err == nil {
			wait, cancel := context.WithTimeout(ctx, 3*time.Minute)
			result, waitErr := task.Wait(wait)
			if wait.Err() != nil {
				task.Cancel()
				result, _ = task.Wait(context.WithoutCancel(ctx))
			}
			cancel()
			out.SDKUsage = result.Usage
			err = waitErr
		}
	}
	gradeErr := err
	if gradeErr == nil {
		gradeErr = t.fixture.grade(t.dir, ticket, before)
	}
	out.Passed = gradeErr == nil
	out.Error = errorString(gradeErr)
	out.Primary, out.Summary = t.primary.usage, t.summary.usage
	out.Compacted = out.Summary.Requests > 0
	out.Seconds = time.Since(start).Seconds()
	return out, err
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() (err error) {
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
	flag.Parse()
	if *qual {
		if *live {
			return errors.New("--qualify and --live are mutually exclusive")
		}
		return runQualification()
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
	if *output == "" || *pricingPath == "" || !positiveFinite(*budget) || *repeat < 1 {
		return errors.New("pricing, output, finite positive budget and positive repetition required")
	}
	p, e := readPricing(*pricingPath)
	if e != nil {
		return e
	}
	out, e := os.OpenFile(*output, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	m := newMeter(*budget, out)
	m.prices = p
	fx := newFixture(*workload, *repeat)
	hash, e := fx.digest()
	if e != nil {
		return e
	}
	if e := m.record(map[string]any{"kind": "manifest", "model": modelID, "fixture_sha256": hash, "pricing": p, "policy": *policy, "workload": *workload, "cadence": *cadence, "repeat": *repeat, "first": *first, "revision": revision(), "dirty": dirty()}); e != nil {
		return e
	}
	dir, e := os.MkdirTemp("", "compaction-bench-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(dir)
	ctx := context.Background()
	t, e := newTrial(ctx, "", m, fx, *policy, fmt.Sprintf("compaction-%s-%s-%d-%s", *workload, *cadence, *repeat, *policy), dir)
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, t.close(ctx)) }()
	var previousEnd time.Time
	for turn := 1; turn <= taskCount; turn++ {
		if err := pauseBefore(ctx, realClock, *cadence, turn, previousEnd); err != nil {
			return err
		}
		row, taskErr := t.task(ctx, turn)
		previousEnd = realClock.now()
		if err := m.record(map[string]any{"kind": "task", "task": row, "spent_usd": m.spent}); err != nil {
			return errors.Join(taskErr, err)
		}
		if taskErr != nil || m.stopped != nil {
			return errors.Join(taskErr, m.stopped)
		}
	}
	return nil
}

func positiveFinite(value float64) bool {
	return value > 0 && !math.IsInf(value, 0)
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
	if p.Currency != "USD" || !positiveFinite(p.Uncached) || !positiveFinite(p.CacheRead) || !positiveFinite(p.CacheWrite) || !positiveFinite(p.Output) {
		return p, errors.New("invalid frozen prices")
	}
	return p, nil
}
func revision() string { out, _ := execGit("rev-parse", "HEAD"); return out }
func dirty() bool      { out, _ := execGit("status", "--short"); return strings.TrimSpace(out) != "" }
func execGit(args ...string) (string, error) {
	b, e := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(b)), e
}
