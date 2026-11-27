package yaml_test

import (
	"context"
	"github.com/tfukaza/zenloop/sdk/model"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/code"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
)

func TestDeferredToolsYAMLInheritanceAndClearing(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".zenloop", "config.yaml")
	for _, root := range []string{"", "root:\n  deferred_tools: []\n"} {
		if err := os.WriteFile(path, []byte("defaults:\n  tools: [write]\n  deferred_tools: [read]\n"+root), 0600); err != nil {
			t.Fatal(err)
		}
		document, err := codeyaml.Load(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		config, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), document.Defaults, document.Root)
		if err != nil {
			t.Fatal(err)
		}
		if root == "" && !reflect.DeepEqual(config.DeferredTools, []string{"read"}) {
			t.Fatal("omission lost inherited deferred tools")
		}
		if root != "" && len(config.DeferredTools) != 0 {
			t.Fatal("explicit empty did not clear")
		}
	}
	if err := os.WriteFile(path, []byte("root:\n  deferred_tools: [read]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	document, err := codeyaml.Load(t.Context(), dir)
	if err == nil {
		_, err = code.ResolveAgentConfig(code.DefaultAgentConfig(), document.Root)
	}
	if err == nil {
		t.Fatal("immediate/deferred overlap accepted")
	}
}

func TestDeferredToolsReloadChangesExposureWithoutInference(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, ".zenloop", "config.yaml"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("defaults:\n  compaction: {enabled: false}\nroot:\n  tools: [write]\n  deferred_tools: [read]\n")
	var requests []model.Request
	m := harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		requests = append(requests, r)
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})
	session, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: m})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	check := func(wantRead bool) {
		t.Helper()
		if err := session.Start("Inspect"); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, d := range requests[len(requests)-1].Tools().All() {
			names = append(names, d.Name())
		}
		if slices.Contains(names, "read") != wantRead {
			t.Fatalf("read visibility %v: %v", wantRead, names)
		}
	}
	check(false)
	for _, target := range []struct {
		text string
		read bool
	}{{"tools: [read]\n  deferred_tools: []", true}, {"tools: [write]\n  deferred_tools: [read]", false}} {
		write("defaults:\n  compaction: {enabled: false}\nroot:\n  " + target.text + "\n")
		before := len(requests)
		op, err := session.Reload(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(requests) != before {
			t.Fatal("reload invoked model")
		}
		check(target.read)
	}
}
