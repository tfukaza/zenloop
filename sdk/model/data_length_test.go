package model_test

import (
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestToolResultDataLength(t *testing.T) {
	for _, raw := range [][]byte{nil, {}, []byte("null"), []byte(`{"text":"hello\n中文"}`), []byte(" {\"value\":1} "), []byte("broken\xff")} {
		expected := len(raw)
		result := model.NewToolResult(model.ToolResultInput{CallID: "call", Data: raw})
		if len(raw) > 0 {
			raw[0] = '!'
		}
		for _, copy := range []model.ToolResult{result, result.WithCorrelation("native", "echo"), model.NewToolResult(result.Input())} {
			// Runtime assertion allows the benchmark suite to compile against baseline.
			sized, ok := any(copy).(interface{ DataLen() int })
			if !ok {
				t.Fatal("ToolResult.DataLen is unavailable")
			}
			if sized.DataLen() != expected || copy.Data().Len() != expected {
				t.Fatalf("wrong length for %q: %d want %d", copy.Data().String(), sized.DataLen(), expected)
			}
		}
	}
	var result model.ToolResult
	if err := json.Unmarshal([]byte(`{"call_id":"c","name":"echo","data":{"text":"x"}}`), &result); err != nil {
		t.Fatal(err)
	}
	sized, ok := any(result).(interface{ DataLen() int })
	if !ok || sized.DataLen() != len(`{"text":"x"}`) {
		t.Fatal("unmarshal lost data length")
	}
	zero := model.ToolResult{}
	sized, ok = any(zero).(interface{ DataLen() int })
	if !ok || sized.DataLen() != 0 {
		t.Fatal("zero value has nonzero length")
	}
}
