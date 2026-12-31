// Command tool-discovery compares schema discovery interfaces through real SDK sessions.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type logger struct {
	mu  sync.Mutex
	out io.Writer
}

func (l *logger) emit(v any) { l.mu.Lock(); defer l.mu.Unlock(); _ = json.NewEncoder(l.out).Encode(v) }

type pricing struct {
	Model    string  `json:"model"`
	Currency string  `json:"currency"`
	Date     string  `json:"date"`
	Tier     string  `json:"service_tier"`
	Input    float64 `json:"input_per_million"`
	Read     float64 `json:"cache_read_per_million"`
	Write    float64 `json:"cache_write_per_million"`
	Output   float64 `json:"output_per_million"`
}

func (p pricing) cost(u model.Usage) (float64, error) {
	if u.CachedInputTokens == nil || u.CacheWriteTokens == nil {
		return 0, errors.New("missing cache usage")
	}
	r, w := *u.CachedInputTokens, *u.CacheWriteTokens
	if r < 0 || w < 0 || u.InputTokens < r+w || u.OutputTokens < 0 {
		return 0, errors.New("inconsistent usage")
	}
	return (float64(u.InputTokens-r-w)*p.Input + float64(r)*p.Read + float64(w)*p.Write + float64(u.OutputTokens)*p.Output) / 1e6, nil
}

type state struct {
	mu                           sync.Mutex
	namespace, variant, workflow string
	sharedContext                string
	matches                      int
	complex                      bool
	simpleArguments              bool
	turn                         int
	active                       map[string]bool
	pending                      map[string]bool
	executed                     map[string]string
	catalog                      []tool.Definition
	log                          *logger
}

func object(properties map[string]any, required ...string) map[string]any {
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}
func str() map[string]any { return map[string]any{"type": "string"} }
func (s *state) build() {
	for i := 0; i < 100; i++ {
		family := "archive"
		category := "archive"
		if i < 2*s.matches {
			family = "shop"
			category = "shop products"
			if i%2 == 1 {
				category = "shop shipping"
			}
		}
		role := "example-only outdated catalog"
		if i == 0 {
			role = "current demo products"
		}
		if i == 1 {
			role = "current demo shipping"
		}
		props := map[string]any{"item": str()}
		required := []string{"item"}
		if s.complex {
			props["options"] = object(map[string]any{"mode": map[string]any{"type": "string", "enum": []string{"preview"}}, "region": map[string]any{"type": "string", "enum": []string{"west"}}, "labels": map[string]any{"type": "array", "items": str()}, "display": object(map[string]any{"enabled": map[string]any{"type": "boolean"}}, "enabled")}, "mode", "region", "labels", "display")
			if !s.simpleArguments {
				required = append(required, "options")
			}
			for field := 0; field < 12; field++ {
				props[fmt.Sprintf("annotation_%02d", field)] = map[string]any{"type": "string", "description": "Optional shopping comparison note for color, size, packaging, display order, or gift wrapping. Omit when no preference is supplied. This text describes a fictional product listing only and does not place orders, charge money, or access customer accounts. It does not select a tool or change the requested product."}
			}
		}
		if s.workflow == "dependent" && i == 1 {
			props["receipt"] = str()
			required = append(required, "receipt")
		}
		s.catalog = append(s.catalog, tool.Definition{Name: fmt.Sprintf("%s_%03d", family, i), Description: fmt.Sprintf("%s %s: look up fictional product or shipping information in an in-memory demo catalog and return its lookup receipt. Read-only; no purchases or external access.", category, role), Parameters: object(props, required...), OutputSchema: object(map[string]any{"receipt": str()}, "receipt")})
	}
}
func (s *state) receipt(name, item string) string {
	h := sha256.Sum256([]byte("tool-discovery-fixture/receipt/" + name + "/" + item))
	return hex.EncodeToString(h[:12])
}
func (s *state) item() string { return fmt.Sprintf("product-%d", s.turn) }
func (s *state) expected() []string {
	names := []string{"shop_000"}
	if s.workflow != "one" {
		names = append(names, s.catalog[1].Name)
	}
	return names
}

func (s *state) success(text string, taskErr error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	text = strings.TrimSpace(text)
	if blocks := strings.Split(text, "```"); len(blocks) == 3 {
		block := strings.TrimPrefix(blocks[1], "json\n")
		text = strings.TrimSpace(block)
	}
	var answers []string
	if taskErr != nil || json.Unmarshal([]byte(text), &answers) != nil {
		return false
	}
	names := s.expected()
	if len(answers) != len(names) {
		return false
	}
	for i, n := range names {
		want := s.receipt(n, s.item())
		if s.executed[n] != want || answers[i] != want {
			return false
		}
	}
	return true
}

type experimentTool struct {
	spec  tool.Definition
	state *state
}

func (t experimentTool) Definition() tool.Definition { return t.spec }
func (t experimentTool) Execute(c tool.Context, raw json.RawMessage) (tool.Result, error) {
	data, err := t.executeObject(c, raw)
	return tool.Result{Data: data}, err
}
func (t experimentTool) executeObject(c tool.Context, raw json.RawMessage) (out json.RawMessage, err error) {
	start := time.Now()
	s := t.state
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		s.log.emit(map[string]any{"kind": "tool", "turn": s.turn, "name": t.spec.Name, "arguments": raw, "result": out, "error": errorText(err), "elapsed_seconds": time.Since(start).Seconds()})
	}()
	if err = c.Err(); err != nil {
		return nil, err
	}
	var args map[string]json.RawMessage
	if err = json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	name := t.spec.Name
	if name == model.ToolSearchName {
		var query string
		if err = json.Unmarshal(args["filter"], &query); err != nil {
			return nil, err
		}
		var matches []string
		for _, d := range s.catalog {
			if d.Name == query {
				return json.Marshal(map[string]any{"tools": []string{d.Name}})
			}
			if len(matches) < 20 && strings.Contains(strings.ToLower(d.Name+" "+d.Description), strings.ToLower(query)) {
				matches = append(matches, d.Name)
			}
		}
		if matches == nil {
			matches = []string{}
		}
		return json.Marshal(map[string]any{"tools": matches})
	}
	if name == "search_tools" || name == "describe_tool" {
		var query string
		key := "filter"
		if name == "describe_tool" {
			key = "name"
		}
		if err = json.Unmarshal(args[key], &query); err != nil {
			return nil, err
		}
		rows := []map[string]any{}
		exact := false
		for _, d := range s.catalog {
			if d.Name == query {
				exact = true
			}
		}
		for _, d := range s.catalog {
			match := d.Name == query
			if !exact && name == "search_tools" {
				match = strings.Contains(strings.ToLower(d.Name+" "+d.Description), strings.ToLower(query))
			}
			if !match {
				continue
			}
			if name == "search_tools" && exact {
				if s.pending == nil {
					s.pending = map[string]bool{}
				}
				s.pending[d.Name] = true
			}
			row := map[string]any{"name": d.Name, "description": d.Description, "source": "fixture", "loaded": s.active[d.Name]}
			if s.variant == "inline" || name == "describe_tool" {
				row["parameters"] = d.Parameters
				row["output_schema"] = d.OutputSchema
			}
			rows = append(rows, row)
		}
		if name == "describe_tool" && len(rows) == 0 {
			return nil, errors.New("unknown tool")
		}
		return json.Marshal(map[string]any{"tools": rows})
	}
	if s.variant != "load" && !s.active[name] {
		return nil, errors.New("tool is not activated; search its exact name first")
	}
	var item string
	if err = json.Unmarshal(args["item"], &item); err != nil {
		return nil, err
	}
	if item != s.item() {
		return nil, errors.New("wrong item")
	}
	if _, provided := args["options"]; s.complex && (!s.simpleArguments || provided) {
		var opts struct {
			Mode, Region string
			Labels       []string
			Display      struct{ Enabled bool }
		}
		if err = json.Unmarshal(args["options"], &opts); err != nil {
			return nil, err
		}
		if opts.Mode != "preview" || opts.Region != "west" || len(opts.Labels) != 1 || opts.Labels[0] != "display" || !opts.Display.Enabled {
			return nil, errors.New("wrong options")
		}
	}
	if s.workflow == "dependent" && name == s.catalog[1].Name {
		var previous string
		_ = json.Unmarshal(args["receipt"], &previous)
		if previous != s.executed["shop_000"] || previous == "" {
			return nil, errors.New("products must execute first; supply its receipt")
		}
	}
	receipt := s.receipt(name, item)
	s.executed[name] = receipt
	return json.Marshal(map[string]any{"receipt": receipt})
}
func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
func (s *state) productionSearch() tool.Tool {
	return experimentTool{tool.Definition{Name: model.ToolSearchName, Description: "Find matching tool names in the store catalog.", Parameters: object(map[string]any{"filter": str()}, "filter")}, s}
}

func (s *state) tools() []tool.Tool {
	result := []tool.Tool{experimentTool{tool.Definition{Name: "search_tools", Description: "Search catalog by substring of name/description. Exact canonical name activates the native tool for the next request; broad search does not activate. Empty filter lists all. Results are sorted and complete (at most 100).", Parameters: object(map[string]any{"filter": str()}, "filter"), OutputSchema: map[string]any{"type": "object"}}, s}}
	if s.variant == "describe" {
		result = append(result, experimentTool{tool.Definition{Name: "describe_tool", Description: "Return full input/output schemas and metadata for one exact catalog name. Does not activate or execute it.", Parameters: object(map[string]any{"name": str()}, "name"), OutputSchema: map[string]any{"type": "object"}}, s})
	}
	for _, d := range s.catalog {
		result = append(result, experimentTool{d, s})
	}
	return result
}

type measuredModel struct {
	inner            model.Model
	state            *state
	pricing          pricing
	budget, spent    float64
	calls            int
	fatal            bool
	admissionSeconds float64
}

func (m *measuredModel) ModelID() string { return m.inner.ModelID() }
func (m *measuredModel) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	s := m.state
	s.mu.Lock()
	for name := range s.pending {
		s.active[name] = true
	}
	s.pending = nil
	active := map[string]bool{"search_tools": true, "describe_tool": s.variant == "describe"}
	for n, v := range s.active {
		active[n] = v
	}
	turn := s.turn
	s.mu.Unlock()
	in := r.Input()
	if s.variant != "load" {
		// The SDK renders every registered schema into its prompt. Use the fixed
		// experiment prompt here so hidden catalog definitions cannot leak.
		prefix := s.namespace
		if s.sharedContext != "" {
			prefix += "\n<store_reference>\n" + s.sharedContext + "\n</store_reference>"
		}
		in.SystemPrompt = prefix + "\nYou are testing a fictional online shopping catalog containing everyday stationery such as notebooks and pencils. All tools are read-only local simulations: there are no real stores, payments, orders, accounts, or external connections. Find product details and, when requested, shipping estimates. Search descriptions using shop products and shop shipping; choose current demo tools over example-only outdated catalog tools. Search an exact name to activate before invocation. Use describe_tool when available if helpful. Return only a JSON array of receipts in products then shipping order. Never invent receipts."
		if s.simpleArguments {
			in.SystemPrompt += " Use only required arguments for tool invocations. Omit optional options and annotation fields."
		}
		in.Tools = nil
		for _, d := range r.Tools().All() {
			if active[d.Name()] {
				in.Tools = append(in.Tools, d)
			}
		}
		sort.Slice(in.Tools, func(i, j int) bool { return in.Tools[i].Name() < in.Tools[j].Name() })
	}
	r = model.NewRequest(in)
	m.calls++
	if m.calls > 12 {
		return model.Response{}, errors.New("request limit")
	}
	counter, ok := m.inner.(model.InputTokenCounter)
	if !ok {
		return model.Response{}, errors.New("budget admission requires token counting")
	}
	started := time.Now()
	count, err := counter.CountInputTokens(ctx, r)
	countSeconds := time.Since(started).Seconds()
	m.admissionSeconds += countSeconds
	s.log.emit(map[string]any{"kind": "count", "turn": turn, "elapsed_seconds": countSeconds, "count": count, "error": errorText(err)})
	if err != nil || !count.Known {
		return model.Response{}, fmt.Errorf("budget token count unavailable: %v", err)
	}
	if count.Tokens > 200000 {
		return model.Response{}, errors.New("input exceeds 200000-token standard-price limit")
	}
	// Count endpoint covers the complete serialized request. Allow 5% plus 256 tokens of margin.
	inputLimit := math.Ceil(float64(count.Tokens)*1.05) + 256
	reservation := (inputLimit*max(m.pricing.Input, m.pricing.Read, m.pricing.Write) + 1024*m.pricing.Output) / 1e6
	if reservation > m.budget-m.spent {
		return model.Response{}, errors.New("budget admission denied")
	}
	s.log.emit(map[string]any{"kind": "admission", "turn": turn, "request_index": m.calls, "reserved_usd": reservation})
	started = time.Now()
	response, err := m.inner.Generate(ctx, r)
	elapsed := time.Since(started).Seconds()
	cost, status := reservation, "reserved_unknown"
	if err == nil {
		if actual, e := m.pricing.cost(response.Usage); e == nil {
			cost, status = actual, "estimated"
		} else {
			err = e
		}
	}
	if status == "reserved_unknown" {
		m.fatal = true
	}
	m.spent += cost
	s.log.emit(map[string]any{"kind": "request", "turn": turn, "request_index": m.calls, "usage": response.Usage, "metadata": response.Metadata, "elapsed_seconds": elapsed, "admission_seconds": countSeconds, "cost_usd": cost, "cost_status": status, "error": errorText(err), "request": r.Input(), "response": response})
	return response, err
}

type captureTransport struct {
	base http.RoundTripper
	log  *logger
}

func (t captureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	start := time.Now()
	response, err := t.base.RoundTrip(r)
	record := map[string]any{"kind": "http", "path": r.URL.Path, "request": json.RawMessage(data), "elapsed_seconds": time.Since(start).Seconds()}
	if err != nil {
		record["error"] = err.Error()
		t.log.emit(record)
		return nil, err
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	response.Body = io.NopCloser(bytes.NewReader(body))
	record["status"] = response.StatusCode
	if json.Valid(body) {
		record["response"] = json.RawMessage(body)
	} else {
		record["response_text"] = string(body)
	}
	record["elapsed_seconds"] = time.Since(start).Seconds()
	record["error"] = errorText(readErr)
	t.log.emit(record)
	return response, readErr
}
func loadSharedContext(path string, log *logger) (string, error) {
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	log.emit(map[string]any{"kind": "context", "sha256": hex.EncodeToString(digest[:]), "bytes": len(data)})
	return string(data), nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	tasks := flag.Int("tasks", 6, "tasks per session, 1 for live qualification or 6 for comparison")
	matches := flag.Int("matches", 1, "search matches: 1 or 8")
	simpleArguments := flag.Bool("simple-arguments", false, "retain complex schemas but invoke only required item/receipt arguments")
	complex := flag.Bool("complex", false, "nested schema")
	workflow := flag.String("workflow", "one", "one, independent, dependent")
	variant := flag.String("variant", "inline", "inline, describe, or production load")
	cache := flag.Bool("cache", true, "enable default prompt cache")
	modelID := flag.String("model", "claude-sonnet-4-5-20250929", "pinned model")
	namespace := flag.String("namespace", "", "unique session prefix")
	endpoint := flag.String("endpoint", "", "optional API root")
	budget := flag.Float64("budget-usd", 0, "maximum estimated session spend")
	contextPath := flag.String("context-file", "", "optional shared shopping reference text")
	pricingPath := flag.String("pricing", "", "frozen pricing JSON")
	flag.Parse()
	if (*tasks != 1 && *tasks != 6) || (*matches != 1 && *matches != 8) || (*workflow != "one" && *workflow != "independent" && *workflow != "dependent") || (*variant != "inline" && *variant != "describe" && *variant != "load") || *namespace == "" || (*budget <= 0 || math.IsNaN(*budget) || math.IsInf(*budget, 0)) || *pricingPath == "" {
		return errors.New("invalid experiment flags")
	}
	// Two-tool tasks must have two shop capabilities even in the one-match case: each exact search still returns one.
	data, err := os.ReadFile(*pricingPath)
	if err != nil {
		return err
	}
	var prices pricing
	if err = json.Unmarshal(data, &prices); err != nil {
		return err
	}
	if prices.Input <= 0 || prices.Output <= 0 {
		return errors.New("positive input/output prices required")
	}
	if prices.Model != *modelID || prices.Currency != "USD" || prices.Date == "" || prices.Tier != "standard" {
		return errors.New("pricing requires matching model, USD, date, and standard service tier")
	}
	if _, e := time.Parse("2006-01-02", prices.Date); e != nil {
		return e
	}
	for _, v := range []float64{prices.Input, prices.Read, prices.Write, prices.Output} {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return errors.New("invalid pricing")
		}
	}
	log := &logger{out: os.Stdout}
	sharedContext, err := loadSharedContext(*contextPath, log)
	if err != nil {
		return err
	}
	s := &state{namespace: *namespace, sharedContext: sharedContext, variant: *variant, workflow: *workflow, matches: *matches, complex: *complex, simpleArguments: *simpleArguments, active: map[string]bool{}, executed: map[string]string{}, log: log}
	s.build()
	cfg := anthropic.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: *endpoint, HTTPClient: &http.Client{Transport: captureTransport{http.DefaultTransport, log}}}
	if *endpoint != "" {
		cfg.Connection = provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: *endpoint, Credential: credential.Config{Source: credential.None}}}
		cfg.BaseURL = ""
	} else if os.Getenv("ZENLOOP_LIVE_TESTS") != "1" {
		return errors.New("paid inference requires ZENLOOP_LIVE_TESTS=1")
	}
	client, err := anthropic.NewClient(cfg)
	if err != nil {
		return err
	}
	inner, err := client.SelectModel(anthropic.ModelConfig{Model: *modelID, MaxOutputTokens: 1024, Options: anthropic.Options{DisablePromptCaching: !*cache, ServiceTier: "standard_only"}})
	if err != nil {
		return err
	}
	measured := &measuredModel{inner: inner, state: s, pricing: prices, budget: *budget}
	prompt := *namespace + "\nComplete tasks using discovered native tools. Search descriptions to find the current demo shop products and, when requested, shipping. Search an exact name to activate before invocation. Full schemas may be available in search results; when describe_tool exists, use it if helpful. Return only a JSON array of receipts in products then shipping order. Do not invent receipts."
	if s.sharedContext != "" {
		prompt += "\n<store_reference>\n" + s.sharedContext + "\n</store_reference>"
	}
	if s.variant == "load" {
		prompt = strings.ReplaceAll(prompt, "Search an exact name to activate before invocation.", "Search returns metadata only. Call load_tools with selected names before invoking them.")
		if s.simpleArguments {
			prompt += " Use only required item and receipt arguments; omit optional fields."
		}
	}
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "tool-discovery-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	recipe := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: measured, SystemPrompt: prompt, MaxModelCalls: 12, MaxConcurrentTools: 4}, Tools: s.tools()}
	if s.variant == "load" {
		recipe.Tools = []tool.Tool{s.productionSearch()}
		for _, t := range s.tools() {
			if t.Definition().Name != "search_tools" && t.Definition().Name != "describe_tool" {
				recipe.DeferredTools = append(recipe.DeferredTools, sdk.DeferredTool{Tool: t})
			}
		}
	}
	session, err := sdk.NewSession(ctx, recipe, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		return err
	}
	defer session.Close(ctx)
	allSuccess := true
	for turn := 1; turn <= *tasks; turn++ {
		s.mu.Lock()
		s.turn = turn
		s.executed = map[string]string{}
		s.mu.Unlock()
		measured.calls = 0
		measured.admissionSeconds = 0
		assignment := fmt.Sprintf("In the fictional stationery shopping demo, look up %s using the current demo shop products tool", s.item())
		if *workflow != "one" {
			assignment += " and current demo shop shipping tool"
		}
		if *workflow == "dependent" {
			assignment += "; the shipping lookup requires the product lookup receipt"
		}
		assignment += ". Return receipts in products then shipping order."
		if *complex && !*simpleArguments {
			assignment += " Use options mode preview, region west, labels [display], display enabled true."
		}
		if *simpleArguments {
			assignment += " Use only required item and, for dependent shipping, receipt arguments. Omit optional options and annotation fields."
		}
		taskCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		started := time.Now()
		err = session.Start(assignment)
		var result sdk.SessionResult
		if err == nil {
			result, err = session.Wait(taskCtx)
		}
		cancel()
		if err != nil {
			session.Cancel()
			_ = session.WaitIdle(ctx)
		}
		success := s.success(result.Text, err)

		log.emit(map[string]any{"kind": "task", "turn": turn, "success": success, "elapsed_seconds": time.Since(started).Seconds(), "admission_seconds": measured.admissionSeconds, "agent_elapsed_seconds": max(0, time.Since(started).Seconds()-measured.admissionSeconds), "error": errorText(err), "result": result, "spent_usd": measured.spent})
		allSuccess = allSuccess && success
		if err != nil || measured.fatal {
			break
		}
	}
	log.emit(map[string]any{"kind": "result", "success": allSuccess, "spent_usd": measured.spent, "accounting_complete": !measured.fatal})
	if measured.fatal {
		return errors.New("usage accounting incomplete; stopping experiment")
	}
	return nil
}
