package tools_test

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	p "github.com/tfukaza/zenloop/sdk/messaging/tools"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// TestToolSchemaContracts preserves the contracts captured before the schema directive migration.
func TestToolSchemaContracts(t *testing.T) {
	data, err := os.ReadFile("testdata/tool_schemas.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]json.RawMessage
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []tool.Tool{p.Publish{}, p.Subscribe{}, p.Unsubscribe{}, p.ListQueues{}, p.PeekMessages{}, p.DeleteQueue{}} {
		d := candidate.Definition()
		t.Run(d.Name, func(t *testing.T) {
			got, err := json.Marshal(map[string]any{"parameters": d.Parameters, "output_schema": d.OutputSchema})
			if err != nil {
				t.Fatal(err)
			}
			var expected any
			decoder := json.NewDecoder(bytes.NewReader(want[d.Name]))
			decoder.UseNumber()
			if err := decoder.Decode(&expected); err != nil {
				t.Fatal(err)
			}
			normalized, err := json.Marshal(expected)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, normalized) {
				t.Fatalf("schema contract changed: got %s; want %s", got, normalized)
			}
		})
	}
}
