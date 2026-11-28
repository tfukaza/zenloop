package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestSettingsInspectReadsProjectWithoutBinding(t *testing.T) {
	t.Setenv("ZLC_SETTINGS_CLI_KEY", "credential-value-sentinel")
	project := t.TempDir()
	dir := filepath.Join(project, ".zenloop")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const configuration = `session:
  clients:
    fixture: {provider: openai, connection: {gateway: {url: "https://example.test/private-path-sentinel", credential: {source: env, variable: ZLC_SETTINGS_CLI_KEY}}}}
  work_limits: {max_background_tools: 8}
root:
  model: {id: local-choice}
  system_prompt: private-prompt-sentinel
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(configuration), 0600); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(project, ".agents", "skills", "invalid")
	if err := os.MkdirAll(skill, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("invalid metadata"), 0600); err != nil {
		t.Fatal(err)
	}
	prior := resolveModel
	t.Cleanup(func() { resolveModel = prior })
	resolveModel = func(context.Context, code.ModelDefinition) (model.Model, error) {
		t.Fatal("settings inspection constructed a model")
		return nil, nil
	}
	var output, diagnostics bytes.Buffer
	if err := run(t.Context(), []string{"settings", "inspect", "--cwd", project}, strings.NewReader(""), &output, &diagnostics); err != nil {
		t.Fatal(err)
	}
	var result api.ProjectSettings
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.MaxBackgroundTools != 8 || len(result.Models) != 1 || result.Models[0].Model != "local-choice" ||
		result.Models[0].Client != "fixture" || len(result.Credentials) != 1 || result.Credentials[0].State != "set" || result.Credentials[0].Route != "https://example.test" {
		t.Fatalf("settings inspection: %+v", result)
	}
	if strings.Contains(output.String()+diagnostics.String(), "sentinel") {
		t.Fatal("settings inspection disclosed credential or prompt data")
	}
}
