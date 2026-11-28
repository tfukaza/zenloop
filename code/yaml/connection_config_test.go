package yaml

import (
	"context"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code/internal/testfixture"
)

func TestProjectCredentialDefinitions(t *testing.T) {
	for _, tc := range []struct {
		config string
		valid  bool
	}{

		{"clients: {company: {provider: openai, connection: {credential: {source: env, variable: TEAM_KEY}}}}", true},
		{"clients: {company: {provider: openai, connection: {credential: {source: keychain}}}}", true},
		{"clients: {company: {provider: openai}}", true},
		{"clients: {}", true},
		{"clients: {company: {provider: openai, connection: {credential: {source: env}}}}", true},
		{"clients: {company: {provider: openai, connection: {credential: {source: env, variable: 'a=b'}}}}", false},
		{"clients: {company: {provider: openai, connection: {credential: {source: auto}}}}", false},
		{"clients: {company: {provider: openai, connection: {credential: {source: callback}}}}", false},
		{"clients: {company: {provider: unknown}}", false},
		{"clients: {company: {provider: openai, connection: {credential: {source: command, command: [echo]}}}}", false},
		{"credentials: {openai: {source: env}}", false},
		{"proxy: {}", false},
		{"model: {provider: openai}", false},
		{"model: {client: company, base_url: 'https://example.test'}", false},
		{"clients: PRIVATE_SENTINEL", false},
		{"clients: {company: {provider: openai, connection: {credential: {source: {PRIVATE_SENTINEL: value}}}}}", false},
	} {
		t.Run(tc.config, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(testfixture.RootYAML(tc.config)), 0600); err != nil {
				t.Fatal(err)
			}
			defs, err := LoadClientDefinitions(context.Background(), dir)
			if err != nil && strings.Contains(err.Error(), "PRIVATE_SENTINEL") {
				t.Fatal("configuration leaked secret sentinel")
			}
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
			if tc.valid && len(defs) > 0 && defs["company"].Connection.Credential.Variable != "" && defs["company"].Connection.Credential.Variable != "TEAM_KEY" {
				t.Fatal("wrong environment reference")
			}

		})
	}
	if _, err := agentrecipe.LoadMarkdown(strings.NewReader("---\nname: child\ndescription: child\ncredentials: {openai: {source: auto}}\n---\nPrompt")); err == nil {
		t.Fatal("child credentials accepted")
	}
}
