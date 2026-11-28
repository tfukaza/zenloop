package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/code"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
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
		new            func(string) (model.Model, error)
	}{
		{"openai", "ZENLOOP_OPENAI_MODEL", true, func(id string) (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: id, MaxOutputTokens: 4096, Options: openai.Options{Reasoning: &openai.ReasoningOptions{}}, ReasoningEffort: "low"})
		}},
		{"anthropic", "ZENLOOP_ANTHROPIC_MODEL", true, func(id string) (model.Model, error) {
			budget := int64(1024)
			return bindAnthropicModel(anthropic.ClientConfig{Connection: provider.EnvironmentConnection()}, anthropic.ModelConfig{Model: id, MaxOutputTokens: 4096, Options: anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "enabled", BudgetTokens: &budget}}})
		}},
		{"google", "ZENLOOP_GEMINI_MODEL", false, func(id string) (model.Model, error) {
			return bindGoogleModel(google.ClientConfig{Connection: provider.EnvironmentConnection()}, google.ModelConfig{Model: id, MaxOutputTokens: 4096, Options: google.Options{}, ThinkingLevel: "low"})
		}},
		{"inception", "ZENLOOP_MERCURY_MODEL", false, func(id string) (model.Model, error) {
			summary, wait := true, true
			return bindInceptionModel(inception.ClientConfig{Connection: provider.EnvironmentConnection()}, inception.ModelConfig{Model: id, MaxOutputTokens: 4096, Options: inception.Options{ReasoningSummary: &summary, ReasoningSummaryWait: &wait}, ReasoningEffort: "low"})
		}},
	} {
		t.Run(vendor.name, func(t *testing.T) {
			if os.Getenv(vendor.modelEnv) == "" {
				t.Skipf("set %s", vendor.modelEnv)
			}
			state, err := code.CredentialStore.Inspect(t.Context(), vendor.name)
			if err != nil || state != credential.KeychainPresent {
				t.Skipf("save %s key in OS keychain before live tests", vendor.name)
			}
			m, err := vendor.new(os.Getenv(vendor.modelEnv))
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
