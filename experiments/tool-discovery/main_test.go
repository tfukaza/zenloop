package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func fixture(variant string, matches int, complex bool, workflow string) *state {
	s := &state{namespace: "private-fixture", variant: variant, matches: matches, complex: complex, workflow: workflow, turn: 1, active: map[string]bool{}, executed: map[string]string{}, log: &logger{out: &bytes.Buffer{}}}
	s.build()
	return s
}
func invoke(t *testing.T, s *state, name string, args any) (json.RawMessage, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	for _, tool := range s.tools() {
		if tool.Definition().Name == name {
			value, err := tool.Execute(toolContext(), raw)
			return value.Data, err
		}
	}
	t.Fatal("missing tool", name)
	return nil, nil
}
func toolContext() tool.Context { return tool.Context{Context: context.Background()} }
func TestDiscoveryContract(t *testing.T) {
	for _, variant := range []string{"inline", "describe"} {
		t.Run(variant, func(t *testing.T) {
			s := fixture(variant, 8, true, "dependent")
			raw, err := invoke(t, s, "search_tools", map[string]string{"filter": "shop products"})
			if err != nil {
				t.Fatal(err)
			}
			var got struct{ Tools []map[string]json.RawMessage }
			if err = json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Tools) != 8 || len(s.active) != 0 {
				t.Fatalf("broad search: %d matches, %v active", len(got.Tools), s.active)
			}
			if strings.Contains(string(raw), "annotation_00") != (variant == "inline") {
				t.Fatal("schema exposure differs from variant")
			}
			if variant == "describe" {
				raw, err = invoke(t, s, "describe_tool", map[string]string{"name": "shop_000"})
				if err != nil || !strings.Contains(string(raw), "annotation_00") || len(s.active) != 0 {
					t.Fatal("describe failed or activated")
				}
				if _, err = invoke(t, s, "describe_tool", map[string]string{"name": "missing"}); err == nil {
					t.Fatal("unknown describe passed")
				}
			}
			if _, err = invoke(t, s, "shop_000", map[string]string{"item": "product-1"}); err == nil {
				t.Fatal("hidden call passed")
			}
			for range 2 {
				if _, err = invoke(t, s, "search_tools", map[string]string{"filter": "shop_000"}); err != nil {
					t.Fatal(err)
				}
			}
			if len(s.pending) != 1 || len(s.active) != 0 {
				t.Fatal("exact activation must be pending and idempotent")
			}
			if _, err = invoke(t, s, "shop_000", map[string]string{"item": "product-1"}); err == nil {
				t.Fatal("same-batch pending activation allowed invocation")
			}
			if _, err = invoke(t, s, "search_tools", map[string]string{"filter": "missing"}); err != nil || len(s.active) != 0 || len(s.pending) != 1 {
				t.Fatal("unknown search activates")
			}
		})
	}
}

type scripted struct {
	s    *state
	step int
	turn int
}

func (m *scripted) ModelID() string { return "scripted" }
func (m *scripted) CountInputTokens(context.Context, model.Request) (model.TokenCount, error) {
	return model.TokenCount{Known: true, Tokens: 100}, nil
}
func (m *scripted) Generate(_ context.Context, r model.Request) (model.Response, error) {
	s := m.s
	if s.simpleArguments && !strings.Contains(r.SystemPrompt(), "Omit optional options and annotation fields.") {
		return model.Response{}, fmt.Errorf("simple argument guidance missing")
	}
	if s.sharedContext != "" {
		prefix := s.namespace + "\n<store_reference>\n" + s.sharedContext + "\n</store_reference>\n"
		if !strings.HasPrefix(r.SystemPrompt(), prefix) || strings.Count(r.SystemPrompt(), s.sharedContext) != 1 {
			return model.Response{}, fmt.Errorf("shared shopping reference lost, duplicated, or moved")
		}
	}
	if s.turn != m.turn {
		m.turn = s.turn
		m.step = 0
	}
	if strings.Contains(r.SystemPrompt(), "annotation_00") || strings.Contains(r.SystemPrompt(), "archive_") {
		return model.Response{}, fmt.Errorf("hidden catalog leaked into prompt")
	}
	for _, d := range r.Tools().All() {
		if d.Name() != "search_tools" && d.Name() != "describe_tool" && !s.active[d.Name()] {
			return model.Response{}, fmt.Errorf("hidden native tool %s", d.Name())
		}
	}
	if m.turn > 1 && r.Messages().Len() < 4 {
		return model.Response{}, fmt.Errorf("followup history lost")
	}
	if m.step > 0 {
		last := r.Messages().At(r.Messages().Len() - 1)
		if last.ToolResults().Len() != 1 || last.ToolResults().At(0).HasError() {
			return model.Response{}, fmt.Errorf("missing tool feedback")
		}
	}
	type call struct {
		name string
		args any
	}
	calls := []call{{"search_tools", map[string]string{"filter": "shop products"}}}
	names := s.expected()
	for _, name := range names {
		if s.variant == "describe" {
			calls = append(calls, call{"describe_tool", map[string]string{"name": name}})
		}
		calls = append(calls, call{"search_tools", map[string]string{"filter": name}})
	}
	for _, name := range names {
		args := map[string]any{"item": s.item()}
		if s.complex && !s.simpleArguments {
			args["options"] = map[string]any{"mode": "preview", "region": "west", "labels": []string{"display"}, "display": map[string]bool{"enabled": true}}
		}
		if s.workflow == "dependent" && name == "shop_001" {
			args["receipt"] = s.receipt("shop_000", s.item())
		}
		calls = append(calls, call{name, args})
	}
	z := int64(0)
	response := model.Response{Usage: model.Usage{InputTokens: 100, OutputTokens: 10, CachedInputTokens: &z, CacheWriteTokens: &z}}
	if m.step == len(calls) {
		answers := []string{}
		for _, n := range names {
			answers = append(answers, s.receipt(n, s.item()))
		}
		raw, _ := json.Marshal(answers)
		response.StopReason = model.Complete
		response.Message = model.NewMessage(model.MessageInput{Role: model.Assistant, Text: string(raw)})
		m.step++
		return response, nil
	}
	if m.step > len(calls) {
		return model.Response{}, fmt.Errorf("unexpected extra request")
	}
	next := calls[m.step]
	raw, _ := json.Marshal(next.args)
	response.StopReason = model.ToolCalls
	response.Message = model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: fmt.Sprintf("%d-%d", m.turn, m.step), Name: next.name, Arguments: raw})}})
	m.step++
	return response, nil
}
func TestSDKMatrixRetainsHistoryAndFiltersSchemas(t *testing.T) {
	for _, matches := range []int{1, 8} {
		for _, complex := range []bool{false, true} {
			for _, workflow := range []string{"one", "independent", "dependent"} {
				for _, variant := range []string{"inline", "describe"} {
					t.Run(fmt.Sprintf("%d/%v/%s/%s", matches, complex, workflow, variant), func(t *testing.T) {
						s := fixture(variant, matches, complex, workflow)
						s.sharedContext = "Fictional store reference: the blue notebook has lined paper.\nThe red pencil is sold individually."
						inner := &scripted{s: s}
						m := &measuredModel{inner: inner, state: s, pricing: pricing{Input: 1, Read: 1, Write: 1, Output: 1}, budget: 10}
						ctx := context.Background()
						session, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, MaxModelCalls: 12}, Tools: s.tools()}, sdk.SessionConfig{WorkingDir: t.TempDir()})
						if err != nil {
							t.Fatal(err)
						}
						defer session.Close(ctx)
						for turn := 1; turn <= 6; turn++ {
							s.turn = turn
							s.executed = map[string]string{}
							m.calls = 0
							if err = session.Start(fmt.Sprintf("product-%d", turn)); err != nil {
								t.Fatal(err)
							}
							result, err := session.Wait(ctx)
							if err != nil {
								t.Fatal(err)
							}
							var receipts []string
							if err = json.Unmarshal([]byte(result.Text), &receipts); err != nil {
								t.Fatal(err)
							}
							if len(receipts) != len(s.expected()) {
								t.Fatal("receipt count")
							}
							for i, n := range s.expected() {
								if receipts[i] != s.receipt(n, s.item()) || s.executed[n] != receipts[i] {
									t.Fatal("oracle mismatch")
								}
							}
						}
					})
				}
			}
		}
	}
}
func TestCostAndBudget(t *testing.T) {
	r, w := int64(20), int64(30)
	p := pricing{Input: 3, Read: .3, Write: 3.75, Output: 15}
	got, err := p.cost(model.Usage{InputTokens: 100, CachedInputTokens: &r, CacheWriteTokens: &w, OutputTokens: 10})
	if err != nil || got != .0004185 {
		t.Fatalf("cost %v %v", got, err)
	}
	if _, err = p.cost(model.Usage{InputTokens: 100}); err == nil {
		t.Fatal("missing usage priced as zero")
	}
	if _, err = p.cost(model.Usage{InputTokens: 10, CachedInputTokens: &r, CacheWriteTokens: &w}); err == nil {
		t.Fatal("inconsistent usage accepted")
	}
	s := fixture("inline", 1, false, "one")
	inner := &scripted{s: s}
	m := &measuredModel{inner: inner, state: s, pricing: p, budget: .000001}
	if _, err = m.Generate(context.Background(), model.NewRequest(model.RequestInput{})); err == nil || inner.step != 0 {
		t.Fatal("budget failed to prevent generation")
	}
	m.calls = 12
	if _, err = m.Generate(context.Background(), model.NewRequest(model.RequestInput{})); err == nil {
		t.Fatal("13th generation allowed")
	}
}
func TestDependentArguments(t *testing.T) {
	s := fixture("inline", 1, true, "dependent")
	s.active["shop_000"] = true
	s.active["shop_001"] = true
	args := map[string]any{"item": "product-1", "options": map[string]any{"mode": "preview", "region": "west", "labels": []string{"display"}, "display": map[string]bool{"enabled": true}}, "receipt": "invented"}
	if _, err := invoke(t, s, "shop_001", args); err == nil {
		t.Fatal("invented predecessor accepted")
	}
	args["item"] = "wrong"
	if _, err := invoke(t, s, "shop_000", args); err == nil {
		t.Fatal("wrong item accepted")
	}
}

func TestNativeHTTPFilteringAndCacheAccounting(t *testing.T) {
	for _, cache := range []bool{false, true} {
		t.Run(fmt.Sprint(cache), func(t *testing.T) {
			var log bytes.Buffer
			s := fixture("describe", 8, true, "one")
			s.sharedContext = "Reference note: a \"small\" notebook has 80 pages.\nShipping estimates are fictional."
			s.log = &logger{out: &log}
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				var blocks []struct{ Text string }
				if err := json.Unmarshal(body["system"], &blocks); err != nil || len(blocks) != 1 {
					t.Error("missing system content", err)
				} else {
					wantPrefix := s.namespace + "\n<store_reference>\n" + s.sharedContext + "\n</store_reference>\n"
					if !strings.HasPrefix(blocks[0].Text, wantPrefix) || strings.Count(blocks[0].Text, s.sharedContext) != 1 {
						t.Error("shared reference changed on native wire")
					}
				}
				if strings.Contains(string(body["system"]), "annotation_00") || strings.Contains(string(body["tools"]), "shop_000") {
					t.Error("hidden catalog leaked on wire")
				}
				if strings.HasSuffix(r.URL.Path, "count_tokens") {
					if _, exists := body["cache_control"]; exists {
						t.Error("count request has cache marker")
					}
					fmt.Fprint(w, `{"input_tokens":100}`)
					return
				}
				calls++
				_, marked := body["cache_control"]
				if marked != cache {
					t.Errorf("cache marker=%v want %v", marked, cache)
				}
				fmt.Fprint(w, `{"id":"test","model":"scripted","stop_reason":"end_turn","content":[{"type":"text","text":"[]"}],"usage":{"input_tokens":50,"cache_read_input_tokens":20,"cache_creation_input_tokens":30,"output_tokens":10}}`)
			}))
			defer server.Close()
			client, err := anthropic.NewClient(anthropic.ClientConfig{Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: server.URL, Credential: credential.Config{Source: credential.None}}}, HTTPClient: &http.Client{Transport: captureTransport{http.DefaultTransport, s.log}}})
			if err != nil {
				t.Fatal(err)
			}
			inner, err := client.SelectModel(anthropic.ModelConfig{Model: "scripted", MaxOutputTokens: 1024, Options: anthropic.Options{DisablePromptCaching: !cache, ServiceTier: "standard_only"}})
			if err != nil {
				t.Fatal(err)
			}
			measured := &measuredModel{inner: inner, state: s, pricing: pricing{Input: 3, Read: .3, Write: 3.75, Output: 15}, budget: 1}
			defs := []model.ToolDefinition{}
			for _, tool := range s.tools() {
				d := tool.Definition()
				def, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: d.Name, Description: d.Description, Parameters: d.Parameters, OutputSchema: d.OutputSchema})
				if err != nil {
					t.Fatal(err)
				}
				defs = append(defs, def)
			}
			response, err := measured.Generate(context.Background(), model.NewRequest(model.RequestInput{SystemPrompt: "hidden annotation_00", Tools: defs, Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "test"})}}))
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1 || response.Usage.InputTokens != 100 || measured.spent != .0004185 {
				t.Fatalf("calls=%d usage=%+v cost=%g", calls, response.Usage, measured.spent)
			}
			if strings.Contains(log.String(), "x-api-key") || strings.Contains(log.String(), "authorization") {
				t.Fatal("authentication header captured")
			}
		})
	}
}

func TestOracleRejectsAnswerWithoutExecution(t *testing.T) {
	s := fixture("inline", 1, false, "one")
	answer, _ := json.Marshal([]string{s.receipt("shop_000", "product-1")})
	if s.success(string(answer), nil) {
		t.Fatal("correct-looking answer passed without execution")
	}
	s.executed["shop_000"] = s.receipt("shop_000", "product-0")
	if s.success(string(answer), nil) {
		t.Fatal("previous-turn execution passed")
	}
	s.executed["shop_000"] = s.receipt("shop_000", "product-1")
	if !s.success(string(answer), nil) {
		t.Fatal("valid execution rejected")
	}
	if s.success(`["invented"]`, nil) {
		t.Fatal("wrong answer passed")
	}
}

func TestOracleAcceptsJSONFormattingOnlyAfterExecution(t *testing.T) {
	s := fixture("inline", 1, false, "one")
	receipt := s.receipt("shop_000", "product-1")
	raw, _ := json.Marshal([]string{receipt})
	forms := []string{string(raw), "```json\n" + string(raw) + "\n```", "```\n" + string(raw) + "\n```", "Here are the lookup receipts:\n```json\n" + string(raw) + "\n```"}
	for _, text := range forms {
		if s.success(text, nil) {
			t.Fatal("answer without execution accepted")
		}
	}
	s.executed["shop_000"] = receipt
	for _, text := range forms {
		if !s.success(text, nil) {
			t.Fatalf("valid executed result rejected: %q", text)
		}
	}
	if s.success("Here is an answer: "+string(raw), nil) {
		t.Fatal("arbitrary prose accepted")
	}
}

func TestLoadSharedContext(t *testing.T) {
	var log bytes.Buffer
	logger := &logger{out: &log}
	if got, err := loadSharedContext("", logger); err != nil || got != "" || log.Len() != 0 {
		t.Fatalf("empty optional path: %q %v log=%q", got, err, log.String())
	}
	if _, err := loadSharedContext(filepath.Join(t.TempDir(), "missing"), logger); err == nil || log.Len() != 0 {
		t.Fatal("missing context file accepted or emitted context metadata")
	}
	path := filepath.Join(t.TempDir(), "store.txt")
	const content = "A blue notebook.\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := loadSharedContext(path, logger)
	if err != nil || got != content {
		t.Fatalf("context bytes changed: %q %v", got, err)
	}
	var event struct {
		Kind   string
		Bytes  int
		SHA256 string
	}
	if err := json.Unmarshal(log.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event.Kind != "context" || event.Bytes != len(content) || event.SHA256 != "b0ee6546971823bf595b7cd8c2e211ff5658faa65efaf34b79b9e2041d996514" {
		t.Fatalf("wrong context metadata: %+v", event)
	}
}

type fixedCountModel struct {
	model.Model
	tokens int64
}

func (m fixedCountModel) CountInputTokens(context.Context, model.Request) (model.TokenCount, error) {
	return model.TokenCount{Known: true, Tokens: m.tokens}, nil
}
func TestStandardPriceContextLimit(t *testing.T) {
	for _, tokens := range []int64{200000, 200001} {
		t.Run(fmt.Sprint(tokens), func(t *testing.T) {
			s := fixture("inline", 1, false, "one")
			inner := &scripted{s: s}
			m := &measuredModel{inner: fixedCountModel{Model: inner, tokens: tokens}, state: s, pricing: pricing{Input: 1, Read: 1, Write: 1, Output: 1}, budget: 100}
			_, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{}))
			if tokens > 200000 {
				if err == nil || inner.step != 0 || m.spent != 0 {
					t.Fatalf("oversized input reached generation: err=%v step=%d spent=%g", err, inner.step, m.spent)
				}
			} else if err != nil || inner.step != 1 {
				t.Fatalf("standard-price boundary rejected: %v step=%d", err, inner.step)
			}
		})
	}
}

func TestSimpleArgumentsRetainsSchemasAndValidation(t *testing.T) {
	for _, simple := range []bool{false, true} {
		t.Run(fmt.Sprint(simple), func(t *testing.T) {
			s := fixture("inline", 8, true, "dependent")
			original := s.catalog
			s.simpleArguments = simple
			s.catalog = nil
			s.build()
			registry, err := tool.NewRegistry(s.tools())
			if err != nil {
				t.Fatal(err)
			}
			for i, d := range s.catalog {
				if !reflect.DeepEqual(d.Parameters["properties"], original[i].Parameters["properties"]) {
					t.Fatal("control changed schema properties")
				}
				props := d.Parameters["properties"].(map[string]any)
				if props["options"] == nil {
					t.Fatal("nested options schema removed")
				}
				for field := 0; field < 12; field++ {
					if props[fmt.Sprintf("annotation_%02d", field)] == nil {
						t.Fatal("annotation schema removed")
					}
				}
			}
			args := json.RawMessage(`{"item":"product-1"}`)
			call := model.NewToolCall(model.ToolCallInput{Name: "shop_000", Arguments: args})
			err = registry.ValidateCall(call)
			if (err == nil) != simple {
				t.Fatalf("options omission schema result %v with simple=%v", err, simple)
			}
			s.active["shop_000"] = true
			s.active["shop_001"] = true
			result, err := invoke(t, s, "shop_000", map[string]any{"item": "product-1"})
			if (err == nil) != simple {
				t.Fatalf("options omission execution %v with simple=%v", err, simple)
			}
			if !simple {
				return
			}
			var product struct{ Receipt string }
			if err = json.Unmarshal(result, &product); err != nil {
				t.Fatal(err)
			}
			if product.Receipt == "" {
				t.Fatal("missing lookup receipt")
			}
			if _, err = invoke(t, s, "shop_000", map[string]any{}); err == nil {
				t.Fatal("missing item accepted")
			}
			invalid := map[string]any{"item": "product-1", "options": map[string]any{"mode": "wrong"}}
			if _, err = invoke(t, s, "shop_000", invalid); err == nil {
				t.Fatal("invalid provided options accepted")
			}
			raw, _ := json.Marshal(invalid)
			if err = registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: "shop_000", Arguments: raw})); err == nil {
				t.Fatal("invalid options schema accepted")
			}
			if _, err = invoke(t, s, "shop_001", map[string]any{"item": "product-1"}); err == nil {
				t.Fatal("missing dependent receipt accepted")
			}
			if _, err = invoke(t, s, "shop_001", map[string]any{"item": "product-1", "receipt": "wrong"}); err == nil {
				t.Fatal("wrong dependent receipt accepted")
			}
			result, err = invoke(t, s, "shop_001", map[string]any{"item": "product-1", "receipt": product.Receipt})
			if err != nil {
				t.Fatal(err)
			}
			var shipping struct{ Receipt string }
			if err = json.Unmarshal(result, &shipping); err != nil {
				t.Fatal(err)
			}
			answer, _ := json.Marshal([]string{product.Receipt, shipping.Receipt})
			if !s.success(string(answer), nil) {
				t.Fatal("valid simple invocation failed oracle")
			}
			s.executed = map[string]string{}
			if s.success(string(answer), nil) {
				t.Fatal("simple mode bypassed execution oracle")
			}
		})
	}
}

func TestSimpleArgumentsSDKCallsOmitOptions(t *testing.T) {
	for _, variant := range []string{"inline", "describe"} {
		t.Run(variant, func(t *testing.T) {
			s := fixture(variant, 8, true, "dependent")
			s.simpleArguments = true
			var events bytes.Buffer
			s.log = &logger{out: &events}
			s.catalog = nil
			s.build()
			inner := &scripted{s: s}
			m := &measuredModel{inner: inner, state: s, pricing: pricing{Input: 1, Read: 1, Write: 1, Output: 1}, budget: 10}
			session, err := sdk.NewSession(context.Background(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, MaxModelCalls: 12}, Tools: s.tools()}, sdk.SessionConfig{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close(context.Background())
			if err = session.Start("Look up product-1 and its shipping estimate using only required arguments."); err != nil {
				t.Fatal(err)
			}
			result, err := session.Wait(context.Background())
			if !s.success(result.Text, err) {
				t.Fatalf("simple SDK result failed oracle: %+v %v", result, err)
			}
			decoder := json.NewDecoder(&events)
			calls := 0
			for decoder.More() {
				var event struct {
					Kind, Name string
					Arguments  map[string]json.RawMessage
				}
				if err := decoder.Decode(&event); err != nil {
					t.Fatal(err)
				}
				if event.Kind != "tool" || !strings.HasPrefix(event.Name, "shop_") {
					continue
				}
				calls++
				if _, exists := event.Arguments["options"]; exists {
					t.Fatal("simple control supplied optional options")
				}
				if event.Name == "shop_001" && event.Arguments["receipt"] == nil {
					t.Fatal("dependent receipt omitted")
				}
			}
			if calls != 2 {
				t.Fatalf("expected two actual minimal-argument calls, got %d", calls)
			}

		})
	}
}

// productionDiscoveryModel qualifies the real SDK discovery path, not the legacy
// benchmark's schema filtering or activation emulation.
type productionDiscoveryModel struct {
	step int
	s    *state
}

func (m *productionDiscoveryModel) ModelID() string { return "production-discovery-fixture" }
func (m *productionDiscoveryModel) CountInputTokens(context.Context, model.Request) (model.TokenCount, error) {
	return model.TokenCount{Known: true, Tokens: 100}, nil
}
func (m *productionDiscoveryModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	if strings.Contains(r.SystemPrompt(), "annotation_00") {
		return model.Response{}, fmt.Errorf("input schema repeated in system prompt")
	}
	exposed := map[string]bool{}
	for _, d := range r.Tools().All() {
		exposed[d.Name()] = true
	}
	if m.step < 2 && (exposed["shop_000"] || exposed["shop_001"]) {
		return model.Response{}, fmt.Errorf("deferred schema exposed before loading")
	}
	if m.step >= 2 && (!exposed["shop_000"] || !exposed["shop_001"]) {
		return model.Response{}, fmt.Errorf("batch loading did not expose both tools")
	}
	if m.step == 1 || m.step == 2 {
		last := r.Messages().At(r.Messages().Len() - 1)
		if last.ToolResults().Len() != 1 || last.ToolResults().At(0).HasError() || strings.Contains(last.ToolResults().At(0).Data().String(), "annotation_00") {
			return model.Response{}, fmt.Errorf("discovery/load result leaked schema or failed: %+v", last.ToolResults())
		}
	}
	z := int64(0)
	out := model.Response{Usage: model.Usage{InputTokens: 100, OutputTokens: 10, CachedInputTokens: &z, CacheWriteTokens: &z}}
	var name string
	var args any
	switch m.step {
	case 0:
		name = model.ToolSearchName
		args = map[string]any{"filter": "shop products"}
	case 1:
		name = "load_tools"
		args = map[string]any{"names": []string{"shop_000", "shop_001"}}
	case 2:
		name = "shop_000"
		args = map[string]any{"item": "product-1"}
	case 3:
		name = "shop_001"
		args = map[string]any{"item": "product-1", "receipt": m.s.receipt("shop_000", "product-1")}
	case 4:
		raw, _ := json.Marshal([]string{m.s.receipt("shop_000", "product-1"), m.s.receipt("shop_001", "product-1")})
		out.StopReason = model.Complete
		out.Message = model.NewMessage(model.MessageInput{Role: model.Assistant, Text: string(raw)})
		m.step++
		return out, nil
	default:
		return model.Response{}, fmt.Errorf("unexpected generation")
	}
	raw, _ := json.Marshal(args)
	out.StopReason = model.ToolCalls
	out.Message = model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: fmt.Sprintf("production-%d", m.step), Name: name, Arguments: raw})}})
	m.step++
	return out, nil
}
func TestProductionLoadExperiment(t *testing.T) {
	s := fixture("load", 8, true, "dependent")
	s.simpleArguments = true
	s.catalog = nil
	s.build()
	inner := &productionDiscoveryModel{s: s}
	measured := &measuredModel{inner: inner, state: s, pricing: pricing{Input: 1, Read: 1, Write: 1, Output: 1}, budget: 10}
	recipe := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: measured, MaxModelCalls: 12}, Tools: []tool.Tool{s.productionSearch()}}
	for _, candidate := range s.tools() {
		if candidate.Definition().Name != "search_tools" && candidate.Definition().Name != "describe_tool" {
			recipe.DeferredTools = append(recipe.DeferredTools, sdk.DeferredTool{Tool: candidate})
		}
	}
	session, err := sdk.NewSession(t.Context(), recipe, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	if err = session.Start("Look up product-1 and its dependent shipping with only required arguments."); err != nil {
		t.Fatal(err)
	}
	result, err := session.Wait(t.Context())
	if !s.success(result.Text, err) {
		t.Fatalf("production discovery failed: %v, %+v", err, result)
	}
	if inner.step != 5 || result.ToolCalls != 4 {
		t.Fatalf("unexpected production trajectory: %d %+v", inner.step, result)
	}
}

func TestProductionLoadNativeHTTP(t *testing.T) {
	s := fixture("load", 1, true, "one")
	s.simpleArguments = true
	s.catalog = nil
	s.build()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if strings.Contains(string(body["system"]), "annotation_00") || strings.Contains(string(body["messages"]), "annotation_00") {
			t.Error("schema escaped native definitions")
		}
		step := int(calls.Load())
		exposed := strings.Contains(string(body["tools"]), "annotation_00")
		if exposed != (step >= 2) {
			t.Errorf("native exposure at step%d: %v", step, exposed)
		}
		if strings.HasSuffix(r.URL.Path, "count_tokens") {
			fmt.Fprint(w, `{"input_tokens":100}`)
			return
		}
		calls.Add(1)
		content := []map[string]any{}
		stop := "tool_use"
		switch step {
		case 0:
			content = append(content, map[string]any{"type": "tool_use", "id": "search", "name": model.ToolSearchName, "input": map[string]any{"filter": "shop products"}})
		case 1:
			content = append(content, map[string]any{"type": "tool_use", "id": "load", "name": "load_tools", "input": map[string]any{"names": []string{"shop_000"}}})
		case 2:
			content = append(content, map[string]any{"type": "tool_use", "id": "business", "name": "shop_000", "input": map[string]any{"item": "product-1"}})
		case 3:
			stop = "end_turn"
			raw, _ := json.Marshal([]string{s.receipt("shop_000", "product-1")})
			content = append(content, map[string]any{"type": "text", "text": string(raw)})
		default:
			t.Errorf("unexpected model call%d", step)
			w.WriteHeader(500)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"id": fmt.Sprintf("msg-%d", step), "model": "scripted", "role": "assistant", "type": "message", "stop_reason": stop, "content": content, "usage": map[string]any{"input_tokens": 100, "output_tokens": 10, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0}})
	}))
	defer server.Close()
	client, err := anthropic.NewClient(anthropic.ClientConfig{Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: server.URL, Credential: credential.Config{Source: credential.None}}}})
	if err != nil {
		t.Fatal(err)
	}
	inner, err := client.SelectModel(anthropic.ModelConfig{Model: "scripted", MaxOutputTokens: 1024})
	if err != nil {
		t.Fatal(err)
	}
	measured := &measuredModel{inner: inner, state: s, pricing: pricing{Input: 1, Read: 1, Write: 1, Output: 1}, budget: 10}
	recipe := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: measured}, Tools: []tool.Tool{s.productionSearch()}}
	for _, candidate := range s.tools() {
		if candidate.Definition().Name != "search_tools" && candidate.Definition().Name != "describe_tool" {
			recipe.DeferredTools = append(recipe.DeferredTools, sdk.DeferredTool{Tool: candidate})
		}
	}
	session, err := sdk.NewSession(t.Context(), recipe, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	if err = session.Start("Look up product-1."); err != nil {
		t.Fatal(err)
	}
	result, err := session.Wait(t.Context())
	if !s.success(result.Text, err) {
		t.Fatalf("native production flow: %v %+v", err, result)
	}
	if calls.Load() != 4 {
		t.Fatalf("native calls%d", calls.Load())
	}
}
