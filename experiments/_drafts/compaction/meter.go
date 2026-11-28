package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
)

const (
	modelID         = "claude-sonnet-5-5"
	maxOutputTokens = 2048
	maxInputTokens  = 40_000
	maxPrimaryCalls = 7
	maxSummaryCalls = 2
)

type pricing struct {
	Date         string  `json:"date"`
	Uncached     float64 `json:"uncached_per_million"`
	CacheRead    float64 `json:"cache_read_per_million"`
	CacheWrite   float64 `json:"five_minute_cache_write_per_million"`
	Output       float64 `json:"output_per_million"`
	ServiceTier  string  `json:"service_tier"`
	InferenceGeo string  `json:"inference_geo"`
	Currency     string  `json:"currency"`
}

var prices = pricing{
	Date: "2026-11-26", Uncached: 2, CacheRead: 0.10, CacheWrite: 2.50, Output: 10,
	ServiceTier: "standard_only", InferenceGeo: "global", Currency: "USD",
}

type phase struct {
	Requests         int     `json:"requests"`
	UnknownUsage     int     `json:"unknown_usage_requests"`
	InputTokens      int64   `json:"known_input_tokens"`
	UncachedTokens   int64   `json:"known_uncached_input_tokens"`
	CacheReadTokens  int64   `json:"known_cache_read_tokens"`
	CacheWriteTokens int64   `json:"known_cache_write_tokens"`
	OutputTokens     int64   `json:"known_output_tokens"`
	CostUSD          float64 `json:"estimated_cost_usd"`
	ReservedUnknown  float64 `json:"reserved_for_unknown_usd"`
	Seconds          float64 `json:"generation_seconds"`
}

func (p *phase) add(q phase) {
	p.Requests += q.Requests
	p.UnknownUsage += q.UnknownUsage
	p.InputTokens += q.InputTokens
	p.UncachedTokens += q.UncachedTokens
	p.CacheReadTokens += q.CacheReadTokens
	p.CacheWriteTokens += q.CacheWriteTokens
	p.OutputTokens += q.OutputTokens
	p.CostUSD += q.CostUSD
	p.ReservedUnknown += q.ReservedUnknown
	p.Seconds += q.Seconds
}

type wireUsage struct {
	Input  *int64 `json:"input_tokens"`
	Read   *int64 `json:"cache_read_input_tokens"`
	Write  *int64 `json:"cache_creation_input_tokens"`
	Output *int64 `json:"output_tokens"`
}

func (u wireUsage) priced() (phase, bool) {
	for _, n := range []*int64{u.Input, u.Read, u.Write, u.Output} {
		if n == nil || *n < 0 {
			return phase{}, false
		}
	}
	return phase{
		InputTokens:    *u.Input + *u.Read + *u.Write,
		UncachedTokens: *u.Input, CacheReadTokens: *u.Read, CacheWriteTokens: *u.Write, OutputTokens: *u.Output,
		CostUSD: (float64(*u.Input)*prices.Uncached + float64(*u.Read)*prices.CacheRead + float64(*u.Write)*prices.CacheWrite + float64(*u.Output)*prices.Output) / 1e6,
	}, true
}

func reserveForCount(count int64) float64 {
	upper := math.Ceil(float64(count)*1.05) + 256
	return (upper*max(prices.Uncached, prices.CacheRead, prices.CacheWrite) + maxOutputTokens*prices.Output) / 1e6
}

// The scheduler admits one task at a time and joins it before observing the meter.
type meter struct {
	out             *json.Encoder
	budget          float64
	spent           float64
	reservedUnknown float64
	stopped         error
}

func newMeter(budget float64, dest io.Writer) *meter {
	return &meter{budget: budget, out: json.NewEncoder(dest)}
}

func (m *meter) stop(err error) error {
	if m.stopped == nil {
		m.stopped = err
	}
	return m.stopped
}

func (m *meter) record(entry any) error {
	if err := m.out.Encode(entry); err != nil {
		return m.stop(fmt.Errorf("write benchmark evidence: %w", err))
	}
	return nil
}

type exchangeKey struct{}

type exchange struct {
	Kind         string          `json:"kind"`
	Session      string          `json:"session"`
	Turn         int             `json:"turn"`
	Purpose      string          `json:"purpose"`
	Path         string          `json:"path,omitempty"`
	Started      time.Time       `json:"started_at"`
	Ended        time.Time       `json:"ended_at"`
	Status       int             `json:"status,omitempty"`
	Request      json.RawMessage `json:"request,omitempty"`
	Response     json.RawMessage `json:"response,omitempty"`
	Error        string          `json:"error,omitempty"`
	Reservation  float64         `json:"reservation_usd,omitempty"`
	Usage        *phase          `json:"usage,omitempty"`
	CountedInput *int64          `json:"counted_input_tokens,omitempty"`
}

type captureTransport struct{ base http.RoundTripper }

func (t captureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	entry, ok := req.Context().Value(exchangeKey{}).(*exchange)
	if !ok {
		return nil, errors.New("Anthropic request has no benchmark observer")
	}
	entry.Path = req.URL.Path
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	entry.Request = body
	req.Body = io.NopCloser(bytes.NewReader(body))
	// Prevent transport-level replay of a request with a body.
	req.GetBody = nil
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	entry.Status = resp.StatusCode
	const maxBody = 32 << 20
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, errors.New("Anthropic response exceeded capture limit")
	}
	if json.Valid(body) {
		entry.Response = body
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

type meteredModel struct {
	*anthropic.Model
	meter     *meter
	namespace string
	purpose   string
	turn      int
	usage     phase
	first     *phase
	last      time.Time
	admission time.Duration
	native    time.Duration
}

func (m *meteredModel) startTurn(turn int) {
	m.turn, m.usage, m.first = turn, phase{}, nil
	m.admission, m.native = 0, 0
}

func (m *meteredModel) newExchange(kind string) exchange {
	return exchange{Kind: kind, Session: m.namespace, Turn: m.turn, Purpose: m.purpose, Started: time.Now()}
}

func (m *meteredModel) CountInputTokens(ctx context.Context, req model.Request) (model.TokenCount, error) {
	return m.count(ctx, req, "native_count")
}

func (m *meteredModel) count(ctx context.Context, req model.Request, kind string) (model.TokenCount, error) {
	if m.meter.stopped != nil {
		return model.TokenCount{}, m.meter.stopped
	}
	e := m.newExchange(kind)
	count, err := m.Model.CountInputTokens(context.WithValue(ctx, exchangeKey{}, &e), req)
	e.Ended = time.Now()
	if kind == "admission_count" {
		m.admission += e.Ended.Sub(e.Started)
	} else {
		m.native += e.Ended.Sub(e.Started)
	}
	if count.Known {
		e.CountedInput = &count.Tokens
	}
	e.Error = errorString(err)
	return count, errors.Join(err, m.meter.record(e))
}

func (m *meteredModel) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	count, err := m.count(ctx, req, "admission_count")
	if err != nil {
		return model.Response{}, m.meter.stop(fmt.Errorf("budget input count failed: %w", err))
	}
	if !count.Known || count.Tokens < 0 || count.Tokens > maxInputTokens {
		return model.Response{}, m.meter.stop(fmt.Errorf("input count must be known and <= %d tokens, got %+v", maxInputTokens, count))
	}
	reserve := reserveForCount(count.Tokens)
	if reserve > m.meter.budget-m.meter.spent-m.meter.reservedUnknown {
		return model.Response{}, m.meter.stop(fmt.Errorf("budget admission denied for %s at task %d (reserve $%.4f)", m.purpose, m.turn, reserve))
	}
	if err := ctx.Err(); err != nil {
		return model.Response{}, err
	}
	e := m.newExchange("generation")
	e.Reservation = reserve
	resp, genErr := m.Model.Generate(context.WithValue(ctx, exchangeKey{}, &e), req)
	e.Ended = time.Now()
	wire := struct{ Usage wireUsage }{}
	_ = json.Unmarshal(e.Response, &wire)
	usage, known := wire.Usage.priced()
	if !known || e.Status < 200 || e.Status >= 300 {
		usage = phase{UnknownUsage: 1, ReservedUnknown: reserve}
		m.meter.reservedUnknown += reserve
		genErr = errors.Join(genErr, m.meter.stop(errors.New("generation usage unknown; reserved its cost")))
	} else {
		m.meter.spent += usage.CostUSD
		if usage.CostUSD > reserve || m.meter.spent > m.meter.budget {
			genErr = errors.Join(genErr, m.meter.stop(errors.New("observed spend exceeded its reservation")))
		}
	}
	usage.Requests = 1
	usage.Seconds = e.Ended.Sub(e.Started).Seconds()
	if m.first == nil {
		m.first = &usage
	}
	m.last = e.Ended
	m.usage.add(usage)
	e.Usage = &usage
	e.Error = errorString(genErr)
	return resp, errors.Join(genErr, m.meter.record(e))
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

type meteredModel struct {
	*anthropic.Model
	meter              *meter
	namespace, purpose string
	turn               int
	usage              phase
}

func (m *meteredModel) startTurn(turn int) { m.turn, m.usage = turn, phase{} }
func (m *meteredModel) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	count, err := m.Model.CountInputTokens(ctx, req)
	if err != nil || !count.Known {
		return model.Response{}, m.meter.stop(fmt.Errorf("input count unavailable: %w", err))
	}
	reserve := reserveForCount(count.Tokens)
	if reserve > m.meter.budget-m.meter.spent-m.meter.reservedUnknown {
		return model.Response{}, m.meter.stop(errors.New("budget admission denied"))
	}
	e := exchange{Kind: "generation", Session: m.namespace, Turn: m.turn, Purpose: m.purpose, Started: time.Now(), Reservation: reserve}
	resp, genErr := m.Model.Generate(context.WithValue(ctx, exchangeKey{}, &e), req)
	e.Ended = time.Now()
	wire := struct {
		Usage wireUsage `json:"usage"`
	}{}
	_ = json.Unmarshal(e.Response, &wire)
	u, known := wire.Usage.priced()
	if !known || e.Status < 200 || e.Status >= 300 {
		u = phase{UnknownUsage: 1, ReservedUnknown: reserve}
		m.meter.reservedUnknown += reserve
		genErr = errors.Join(genErr, m.meter.stop(errors.New("generation usage unknown")))
	} else {
		m.meter.spent += u.CostUSD
	}
	u.Requests = 1
	u.Seconds = e.Ended.Sub(e.Started).Seconds()
	m.usage.add(u)
	e.Usage = &u
	e.Error = errorString(genErr)
	return resp, errors.Join(genErr, m.meter.record(e))
}

type runClock struct {
	now  func() time.Time
	wait func(context.Context, time.Duration) error
}
type realClock struct{}

func (realClock) now() time.Time { return time.Now() }
func (realClock) wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func pauseBefore(ctx context.Context, c realClock, cadence string, turn int, started time.Time) error {
	if cadence == "pause" && turn == 4 {
		remaining := started.Add(360 * time.Second).Sub(time.Now())
		if remaining > 0 {
			return c.wait(ctx, remaining)
		}
	}
	return nil
}
