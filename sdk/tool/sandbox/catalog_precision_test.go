package sandbox

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestPythonCatalogPreservesSchemaNumbers(t *testing.T) {
	pythonAvailable(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	numbered := tooltest.Fixture{Spec: tool.Definition{Name: "numbered", Description: "Exact numeric schemas", Parameters: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "number", "minimum": json.Number("9007199254740993"), "multipleOf": json.Number("1.2300e+09")}}}, OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer", "maximum": json.Number("9007199254740995")}}}}}
	executor, err := New(Config{Backend: runnerBackend{t: t}, Tools: []tool.Tool{numbered}})
	if err != nil {
		t.Fatal(err)
	}
	output, err := localRun(t, ctx, executor, `
from zenloop_tools import tools
catalog=tools.list()
assert len(catalog)==1
entry=catalog[0]
assert entry["name"]=="numbered"
assert entry["description"]=="Exact numeric schemas"
assert entry["parameters"]["properties"]["n"]["minimum"]==9007199254740993
assert entry["parameters"]["properties"]["n"]["multipleOf"]==1230000000
assert entry["output_schema"]["properties"]["n"]["maximum"]==9007199254740995
print("passed")
`)
	if err != nil || output.Stdout != "passed\n" || output.Stderr != "" {
		t.Fatalf("catalog runner output=%+v error=%v", output, err)
	}
}
