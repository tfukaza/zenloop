package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/work"
)

func TestToolEnvelopeContentsAndInvalidData(t *testing.T) {
	for _, tc := range []struct {
		name  string
		data  json.RawMessage
		valid bool
	}{
		{"nil", nil, true},
		{"object", json.RawMessage(`{"text":"<tag>& 中文\n\"\\","number":9007199254740993}`), true},
		{"empty", json.RawMessage{}, false},
		{"whitespace", json.RawMessage(" \n\t"), false},
		{"incomplete", json.RawMessage(`{"text":"must not leak"`), false},
		{"multiple", json.RawMessage(`{} {}`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := NewToolResult(ToolResultInput{CallID: "call<>&", Data: tc.data, Error: &ToolError{Message: "partial\nerror"}, Work: &work.Info{ID: "work", Kind: work.ToolKind, Status: work.Completed}})
			before := result
			encoded := result.Envelope()
			if strings.HasSuffix(encoded, "\n") {
				t.Fatal("envelope contains trailing newline")
			}
			var got struct {
				CallID string          `json:"call_id"`
				Data   json.RawMessage `json:"data"`
				Error  *ToolError      `json:"error"`
				Work   *work.Info      `json:"work"`
			}
			if err := json.Unmarshal([]byte(encoded), &got); err != nil {
				t.Fatalf("invalid envelope %q: %v", encoded, err)
			}
			if got.CallID != result.CallID() {
				t.Fatalf("call identity changed: %q", got.CallID)
			}
			if tc.valid {
				want, err := json.Marshal(struct {
					CallID string          `json:"call_id,omitempty"`
					Data   json.RawMessage `json:"data"`
					Error  *ToolError      `json:"error"`
					Work   *work.Info      `json:"work,omitempty"`
				}{result.CallID(), tc.data, result.Input().Error, result.Input().Work})
				if err != nil || encoded != string(want) {
					t.Fatalf("envelope wire representation changed: %s, want %s (%v)", encoded, want, err)
				}
				if !reflect.DeepEqual(got.Error, result.Input().Error) || !reflect.DeepEqual(got.Work, result.Input().Work) {
					t.Fatalf("execution metadata changed: %+v", got)
				}
				if !result.Data().Present() {
					if string(got.Data) != "null" {
						t.Fatalf("nil data became %s", got.Data)
					}
				} else {
					var data map[string]any
					decoder := json.NewDecoder(strings.NewReader(string(got.Data)))
					decoder.UseNumber()
					if err := decoder.Decode(&data); err != nil || data["text"] != "<tag>& 中文\n\"\\" || data["number"] != json.Number("9007199254740993") {
						t.Fatalf("data changed: %s (%v)", got.Data, err)
					}
				}
			} else if string(got.Data) != "null" || got.Error == nil || got.Error.Message != "invalid tool result" || got.Work != nil || strings.Contains(encoded, "must not leak") {
				t.Fatalf("invalid data fallback: %s", encoded)
			}
			if result.Data().String() != before.Data().String() || !reflect.DeepEqual(result.Error(), before.Error()) || !reflect.DeepEqual(result.Work(), before.Work()) {
				t.Fatal("encoding mutated input")
			}
		})
	}
}

func BenchmarkToolEnvelope(b *testing.B) {
	for _, tc := range []struct{ name, text string }{
		{"plain", strings.Repeat("x", 4096)},
		{"code", strings.Repeat("<div a=\"x&y\">中文\\path\n</div>", 128)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			data, err := json.Marshal(struct {
				Text string `json:"text"`
			}{tc.text})
			if err != nil {
				b.Fatal(err)
			}
			result := NewToolResult(ToolResultInput{CallID: "call", Data: data})
			b.ReportAllocs()
			for b.Loop() {
				_ = result.Envelope()
			}
		})
	}
}
