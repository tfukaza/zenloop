package integration_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/provider/openrouter"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

// liveModelBudget bounds paid generation across the initial tool round and follow-up.
type liveModelBudget struct {
	model.Model
	calls atomic.Int32
}

func (m *liveModelBudget) ModelID() string { return m.Model.ModelID() }

func (m *liveModelBudget) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	if m.calls.Add(1) > 4 {
		return model.Response{}, fmt.Errorf("live smoke test exceeded four generation calls")
	}
	return m.Model.Generate(ctx, req)
}

// Live tests are deliberately opt-in: normal tests never require credentials,
// contact a vendor, or incur API charges. Model IDs are always explicit.
func TestLiveProviders(t *testing.T) {
	if os.Getenv("ZENLOOP_LIVE_TESTS") != "1" {
		t.Skip("set ZENLOOP_LIVE_TESTS=1 to enable paid API smoke tests")
	}
	for _, vendor := range []struct {
		name, modelEnv string
		count          bool
		new            func(provider.ConnectionConfig, string) (model.Model, error)
	}{
		{"openai", "ZENLOOP_OPENAI_MODEL", true, func(connection provider.ConnectionConfig, id string) (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: connection}, openai.ModelConfig{Model: id, MaxOutputTokens: 4096, Options: openai.Options{Reasoning: &openai.ReasoningOptions{}}, ReasoningEffort: "low"})
		}},
		{"anthropic", "ZENLOOP_ANTHROPIC_MODEL", true, func(connection provider.ConnectionConfig, id string) (model.Model, error) {
			budget := int64(1024)
			return bindAnthropicModel(anthropic.ClientConfig{Connection: connection}, anthropic.ModelConfig{Model: id, MaxOutputTokens: 4096, Options: anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "enabled", BudgetTokens: &budget}}})
		}},
		{"google", "ZENLOOP_GOOGLE_MODEL", false, func(connection provider.ConnectionConfig, id string) (model.Model, error) {
			return bindGoogleModel(google.ClientConfig{Connection: connection}, google.ModelConfig{Model: id, MaxOutputTokens: 4096, Options: google.Options{}, ThinkingLevel: "low"})
		}},
		{"inception", "ZENLOOP_INCEPTION_MODEL", false, func(connection provider.ConnectionConfig, id string) (model.Model, error) {
			summary, wait := true, true
			return bindInceptionModel(inception.ClientConfig{Connection: connection}, inception.ModelConfig{Model: id, MaxOutputTokens: 4096, Options: inception.Options{ReasoningSummary: &summary, ReasoningSummaryWait: &wait}, ReasoningEffort: "low"})
		}},
		{"openrouter", "ZENLOOP_OPENROUTER_MODEL", false, func(connection provider.ConnectionConfig, id string) (model.Model, error) {
			client, err := openrouter.NewClient(openrouter.ClientConfig{Connection: connection})
			if err != nil {
				return nil, err
			}
			return client.SelectModel(openrouter.ModelConfig{Model: id, MaxOutputTokens: 2048})
		}},
	} {
		t.Run(vendor.name, func(t *testing.T) {
			if os.Getenv(vendor.modelEnv) == "" {
				t.Skipf("set %s", vendor.modelEnv)
			}
			m, err := vendor.new(liveEnvironmentConnection(t, vendor.name), os.Getenv(vendor.modelEnv))
			if err != nil {
				t.Fatal(err)
			}
			var echoCalls atomic.Int32
			var wrongValue atomic.Bool
			echo := tooltest.Fixture{Spec: tool.Definition{Name: "echo", Description: "Return the supplied value.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}}, "required": []string{"value"}, "additionalProperties": false}, OutputSchema: tool.TextSchema()}, Fn: func(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error) {
				var args struct {
					Value string `json:"value"`
				}
				if err := tool.DecodeArguments(raw, &args); err != nil {
					return nil, err
				}
				if args.Value != "zenloop-smoke" {
					wrongValue.Store(true)
					return nil, fmt.Errorf("unexpected echo value")
				}
				echoCalls.Add(1)
				return tool.Text(args.Value), nil
			}}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			const prompt = "Call the echo tool with value zenloop-smoke, then reply with the value returned by the tool."
			if vendor.count {
				definition, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: echo.Spec.Name, Description: echo.Spec.Description, Parameters: echo.Spec.Parameters, OutputSchema: echo.Spec.OutputSchema})
				if err != nil {
					t.Fatal(err)
				}
				count, err := m.(model.InputTokenCounter).CountInputTokens(ctx, model.NewRequest(model.RequestInput{
					Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: prompt})}, Tools: []model.ToolDefinition{definition},
				}))
				if err != nil || !count.Known || count.Tokens <= 0 {
					t.Fatalf("preflight count failed: %+v, %v", count, err)
				}
			}
			bounded := &liveModelBudget{Model: m}
			a, err := sdk.NewSession(ctx, &sdk.Agent{Tools: []tool.Tool{echo}, Parameters: agentctx.AgentParameters{Model: bounded, MaxModelCalls: 4}}, sdk.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close(context.Background())
			err = a.Start(prompt)
			if err != nil {
				t.Fatal(err)
			}
			result, err := a.Wait(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if result.ToolCalls < 1 || echoCalls.Load() < 1 || wrongValue.Load() || !strings.Contains(result.Text, "zenloop-smoke") {
				t.Fatalf("expected echo tool/value and final text were not returned: calls=%d, echo=%d, wrongValue=%t, text=%q", result.ToolCalls, echoCalls.Load(), wrongValue.Load(), result.Text)
			}
			err = a.Start("Reply exactly zenloop-smoke without calling tools.")
			if err != nil {
				t.Fatal(err)
			}
			followup, err := a.Wait(ctx)
			if err != nil || !strings.Contains(followup.Text, "zenloop-smoke") {
				t.Fatalf("follow-up with native replay failed: text=%q, error=%v", followup.Text, err)
			}
			if bounded.calls.Load() > 4 {
				t.Fatal("live generation budget was exceeded")
			}
		})
	}
}

// Paid, bounded cache qualification. Implicit caches are service-dependent: their
// observed counters are logged, while Anthropic's explicit cache must write and hit.
func TestLivePromptCaching(t *testing.T) {
	if os.Getenv("ZENLOOP_LIVE_TESTS") != "1" {
		t.Skip("set ZENLOOP_LIVE_TESTS=1 to enable paid API smoke tests")
	}
	var reference strings.Builder
	fmt.Fprintf(&reference, "Cache qualification run %s. Reply exactly OK. Treat this reference as background data.\n", rand.Text())
	for i := range 384 {
		fmt.Fprintf(&reference, "Reference item %d: the repository contains agents, tools, skills, sessions and immutable conversation messages.\n", i)
	}
	for _, vendor := range []struct{ name, modelEnv string }{
		{"anthropic", "ZENLOOP_ANTHROPIC_MODEL"},
		{"openai", "ZENLOOP_OPENAI_MODEL"},
		{"google", "ZENLOOP_GOOGLE_MODEL"},
		{"inception", "ZENLOOP_INCEPTION_MODEL"},
	} {
		t.Run(vendor.name, func(t *testing.T) {
			id := os.Getenv(vendor.modelEnv)
			if id == "" {
				t.Skipf("set %s", vendor.modelEnv)
			}
			connection := liveEnvironmentConnection(t, vendor.name)
			var m model.Model
			var err error
			switch vendor.name {
			case "anthropic":
				m, err = bindAnthropicModel(anthropic.ClientConfig{Connection: connection}, anthropic.ModelConfig{Model: id, MaxOutputTokens: 32})
			case "openai":
				m, err = bindOpenAIModel(openai.ClientConfig{Connection: connection}, openai.ModelConfig{Model: id, MaxOutputTokens: 32})
			case "google":
				m, err = bindGoogleModel(google.ClientConfig{Connection: connection}, google.ModelConfig{Model: id, MaxOutputTokens: 32})
			case "inception":
				m, err = bindInceptionModel(inception.ClientConfig{Connection: connection}, inception.ModelConfig{Model: id, MaxOutputTokens: 32})
			}
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			input := model.RequestInput{SystemPrompt: reference.String(), Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "Reply exactly OK."})}}
			for round := range 3 {
				if round > 0 {
					input.RequestOnlyMessages = []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: fmt.Sprintf("[System notice]\nProbe round %d. Reply exactly OK.", round)})}
				}
				out, err := m.Generate(ctx, model.NewRequest(input))
				if err != nil {
					t.Fatal(err)
				}
				read, write := "unknown", "unknown"
				if out.Usage.CachedInputTokens != nil {
					read = fmt.Sprint(*out.Usage.CachedInputTokens)
				}
				if out.Usage.CacheWriteTokens != nil {
					write = fmt.Sprint(*out.Usage.CacheWriteTokens)
				}
				t.Logf("model=%s round=%d input=%d cache_read=%s cache_write=%s", id, round+1, out.Usage.InputTokens, read, write)
				if vendor.name == "anthropic" {
					if round == 0 && (out.Usage.CacheWriteTokens == nil || *out.Usage.CacheWriteTokens <= 0) {
						t.Fatal("expected an explicit cache write on the first request")
					}
					if round > 0 && (out.Usage.CachedInputTokens == nil || *out.Usage.CachedInputTokens <= 0) {
						t.Fatal("expected the stable prefix to hit despite changing temporary notices")
					}
				}
			}
		})
	}
}

// liveEnvironmentConnection returns the provider's standard environment
// connection. It skips when none of the provider's variables is set and fails
// when the first set variable does not hold a valid key.
func liveEnvironmentConnection(t *testing.T, providerName string) provider.ConnectionConfig {
	t.Helper()
	names := credential.EnvironmentVariables(providerName)
	if !slices.ContainsFunc(names, func(name string) bool { _, ok := os.LookupEnv(name); return ok }) {
		t.Skipf("set one of %s", strings.Join(names, ", "))
	}
	connection := provider.EnvironmentConnection()
	if _, err := connection.Credential.Resolve(t.Context(), providerName); err != nil {
		t.Fatalf("%s credential: %v", providerName, err)
	}
	return connection
}

// TestLiveGoogleToolResultImageRestart sends one request whose tool definition
// changed after an image-bearing tool result. The prefix restart rebuilds that
// result as historical context, so the image must still reach the model.
func TestLiveGoogleToolResultImageRestart(t *testing.T) {
	if os.Getenv("ZENLOOP_LIVE_TESTS") != "1" {
		t.Skip("set ZENLOOP_LIVE_TESTS=1 to enable paid API smoke tests")
	}
	id := os.Getenv("ZENLOOP_GOOGLE_MODEL")
	if id == "" {
		t.Skip("set ZENLOOP_GOOGLE_MODEL")
	}
	connection := liveEnvironmentConnection(t, "google")
	// Native tool loading binds for every model and reports whether this one
	// supports Google tool retrieval, which the prefix restart requires.
	probe, err := bindGoogleModel(google.ClientConfig{Connection: connection}, google.ModelConfig{Model: id, Discovery: model.ToolDiscoveryHybrid})
	if err != nil {
		t.Fatal(err)
	}
	if !model.ToolLoadingCapabilitiesOf(probe).HybridSearch {
		t.Skipf("%s has no Google tool retrieval, so no prefix restart; set ZENLOOP_GOOGLE_MODEL to a model that supports it", id)
	}
	m, err := bindGoogleModel(google.ClientConfig{Connection: connection},
		google.ModelConfig{Model: id, MaxOutputTokens: 1024, ThinkingLevel: "low", Discovery: model.ToolDiscoveryProvider})
	if err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	solid := image.NewRGBA(image.Rect(0, 0, 64, 64))
	draw.Draw(solid, solid.Bounds(), image.NewUniform(color.RGBA{G: 255, A: 255}), image.Point{}, draw.Src)
	if err := png.Encode(&encoded, solid); err != nil {
		t.Fatal(err)
	}
	screenshot, err := model.NewImage("image/png", encoded.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	first, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: "capture", Description: "Capture the screen.", Parameters: map[string]any{"type": "object"}, Deferred: true})
	if err != nil {
		t.Fatal(err)
	}
	updatedInput := first.Input()
	updatedInput.Parameters = map[string]any{
		"type": "object", "properties": map[string]any{"display": map[string]any{"type": "string"}},
		"required": []string{"display"}, "additionalProperties": false,
	}
	updated, err := model.NewToolDefinition(updatedInput)
	if err != nil {
		t.Fatal(err)
	}
	input := model.RequestInput{
		Messages: []model.Message{
			model.NewMessage(model.MessageInput{Role: model.User, Text: "Capture the screen."}),
			model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{
				model.NewToolCall(model.ToolCallInput{ID: "call", Name: "capture", Arguments: json.RawMessage("{}")}),
			}}),
			model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{
				model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "capture", Content: []model.ContentPart{{Text: "captured"}, {Image: screenshot}}}),
			}}),
			model.NewMessage(model.MessageInput{Role: model.User, Text: "Which single color fills the captured screenshot? Reply with only the color name and do not call tools."}),
		},
		Tools:         []model.ToolDefinition{first},
		ActiveTools:   []model.ToolDefinition{updated},
		ToolUpdates:   []model.ToolUpdate{{BeforeMessage: 3, Added: model.NewList([]model.ToolDefinition{updated})}},
		ToolExposures: []model.ToolExposure{{BeforeMessage: 1, Definition: first}},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	prepared, err := model.PrepareRequest(ctx, m, model.NewRequest(input), true)
	if err != nil {
		t.Fatal(err)
	}
	if restarted, _ := prepared.ToolPrefixRestart(); !restarted {
		t.Fatal("changed tool schema did not restart the prefix")
	}
	out, err := m.Generate(ctx, prepared.Request())
	if err != nil {
		t.Fatalf("restarted prefix with a tool result image: %v", err)
	}
	t.Logf("model=%s stop=%s reply=%q", id, out.StopReason, out.Message.Text())
	if !strings.Contains(strings.ToLower(out.Message.Text()), "green") {
		t.Fatalf("reply does not name the image color: %q", out.Message.Text())
	}
}

// TestLiveOpenRouterHybridSearch checks the search exchange on a pinned
// route, including continuation with a compacted exposure. Confirm account
// admission separately because the gateway can expose schemas up front.
func TestLiveOpenRouterHybridSearch(t *testing.T) {
	if os.Getenv("ZENLOOP_LIVE_TESTS") != "1" {
		t.Skip("set ZENLOOP_LIVE_TESTS=1 to enable paid API smoke tests")
	}
	id, route := os.Getenv("ZENLOOP_OPENROUTER_MODEL"), os.Getenv("ZENLOOP_OPENROUTER_ROUTE")
	if id == "" || route == "" {
		t.Skip("set ZENLOOP_OPENROUTER_MODEL and ZENLOOP_OPENROUTER_ROUTE")
	}
	client, err := openrouter.NewClient(openrouter.ClientConfig{Connection: liveEnvironmentConnection(t, "openrouter")})
	if err != nil {
		t.Fatal(err)
	}
	m, err := client.SelectModel(openrouter.ModelConfig{
		Model: id, Discovery: model.ToolDiscoveryHybrid, MaxOutputTokens: 2048,
		Options: openrouter.Options{Provider: &openrouter.ProviderOptions{
			Only: []string{route}, AllowFallbacks: new(false), RequireParameters: new(true),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	const name = "lookup_fixture"
	search := tooltest.Search(name)
	var searches, calls atomic.Int32
	search.Spec.Callbacks.AfterCall = []tool.AfterCallCallback{func(c tool.CallResultContext) {
		if c.Invoked && c.Err == nil {
			searches.Add(1)
		}
	}}
	lookup := tooltest.Fixture{
		Spec: tool.Definition{Name: name, Description: "Get the verification token.", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()},
		Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
			calls.Add(1)
			return tool.Text("zenloop-router-verified"), nil
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	session, err := sdk.NewSession(ctx, &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: m, MaxModelCalls: 4},
		Tools:      []tool.Tool{search}, DeferredTools: []sdk.DeferredTool{{Tool: lookup}},
	}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	run := func(prompt string) {
		t.Helper()
		if err := session.Start(prompt); err != nil {
			t.Fatal(err)
		}
		result, err := session.Wait(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if result.StopReason != model.Complete {
			t.Fatalf("route stopped early: %v", result.StopReason)
		}
	}
	run("Call tool_search to discover the verification tool, invoke the returned tool, then reply with its token.")
	if searches.Load() < 1 || calls.Load() != 1 {
		t.Fatalf("client discovery failed on %s/%s: %d searches and %d lookups", id, route, searches.Load(), calls.Load())
	}
	if err := session.EditContext(ctx, func(c sdk.ContextEditContext) error {
		window, err := c.Editor.Window()
		if err != nil {
			return err
		}
		cursor, err := window.UnitCursor()
		if err != nil {
			return err
		}
		for unit, ok := cursor.Prev(); ok; unit, ok = cursor.Prev() {
			if exposures := unit.ToolExposures(); len(exposures) != 0 {
				return c.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{
					Messages:      []sdk.ContextMessage{{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "The verification tool was found earlier."})}},
					ToolExposures: exposures, ResetToolTimeline: true,
				}))
			}
		}
		return fmt.Errorf("the search did not produce a persistent exposure")
	}); err != nil {
		t.Fatal(err)
	}
	before := searches.Load()
	run("The lookup_fixture tool is already available. Invoke it again and reply with its token.")
	if calls.Load() != 2 || searches.Load() != before {
		t.Fatalf("compacted exposure failed on %s/%s: %d searches and %d lookups", id, route, searches.Load(), calls.Load())
	}
}
