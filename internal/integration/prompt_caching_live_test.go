package integration_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

// Paid, bounded cache qualification. Implicit caches are service-dependent: their
// observed counters are logged, while Claude's explicit cache must write and hit.
func TestLivePromptCaching(t *testing.T) {
	if os.Getenv("ZENLOOP_LIVE_TESTS") != "1" {
		t.Skip("set ZENLOOP_LIVE_TESTS=1 to enable paid API smoke tests")
	}
	var reference strings.Builder
	fmt.Fprintf(&reference, "Cache qualification run %s. Reply exactly OK. Treat this reference as background data.\n", rand.Text())
	for i := range 384 {
		fmt.Fprintf(&reference, "Reference item %d: the repository contains agents, tools, skills, sessions and immutable conversation messages.\n", i)
	}
	for _, vendor := range []struct{ name, modelEnv, keyEnv string }{
		{"anthropic", "ZENLOOP_ANTHROPIC_MODEL", "ANTHROPIC_API_KEY"},
		{"openai", "ZENLOOP_OPENAI_MODEL", "OPENAI_API_KEY"},
		{"google", "ZENLOOP_GEMINI_MODEL", "GOOGLE_API_KEY"},
		{"inception", "ZENLOOP_MERCURY_MODEL", "INCEPTION_API_KEY"},
	} {
		t.Run(vendor.name, func(t *testing.T) {
			id := os.Getenv(vendor.modelEnv)
			if id == "" || os.Getenv(vendor.keyEnv) == "" {
				t.Skipf("set %s and %s", vendor.modelEnv, vendor.keyEnv)
			}
			connection := provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: vendor.keyEnv}}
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
