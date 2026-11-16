package model

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unsafe"
)

func TestPreparedTextExactRawAndSharedJSON(t *testing.T) {
	for _, raw := range []string{"", "plain", "<>&中文", "before\n\"\\after", "\x00\b\f\r\t", "\u2028\u2029", "\xffbefore\nafter\xfe"} {
		p := NewPreparedText(raw)
		if p.quoted != "" && (p.raw != "" || p.recipe != nil) {
			t.Fatal("canonical text retains raw storage")
		}
		if p.String() != raw || p.Len() != len(raw) || p.Empty() != (raw == "") {
			t.Fatalf("raw changed: %q", raw)
		}
		var want bytes.Buffer
		e := json.NewEncoder(&want)
		e.SetEscapeHTML(false)
		if err := e.Encode(raw); err != nil {
			t.Fatal(err)
		}
		parts := []string{}
		for s := range p.JSONParts() {
			parts = append(parts, s)
		}
		if strings.Join(parts, "") != strings.TrimSuffix(want.String(), "\n") {
			t.Fatalf("wire differs for %q", raw)
		}
		i := 0
		for s := range p.JSONParts() {
			if len(s) > 0 && unsafe.StringData(s) != unsafe.StringData(parts[i]) {
				t.Fatal("wire storage rebuilt")
			}
			i++
		}
		if !p.Equal(NewPreparedText(raw)) {
			t.Fatal("independent value unequal")
		}
	}
}

func TestMessagePreparedTextSurvivesMetadataCopies(t *testing.T) {
	m := NewMessage(MessageInput{Role: Assistant, Text: "old\ntext", Reasoning: []string{"thought"}})
	copies := []Message{m.WithToolCalls([]ToolCall{NewToolCall(ToolCallInput{ID: "call", Name: "read"})}), m.WithToolResults(nil), m.WithReplay(NewReplay("p", "m", "e", nil)), m.WithoutReasoning()}
	for _, copy := range copies {
		if copy.Text() != m.Text() || !copy.PreparedText().Equal(m.PreparedText()) {
			t.Fatal("text changed")
		}
		a, b := []string{}, []string{}
		for s := range m.PreparedText().JSONParts() {
			a = append(a, s)
		}
		for s := range copy.PreparedText().JSONParts() {
			b = append(b, s)
		}
		for i := range a {
			if len(a[i]) > 0 && unsafe.StringData(a[i]) != unsafe.StringData(b[i]) {
				t.Fatal("metadata update copied text")
			}
		}
	}
	if m.Reasoning().Len() != 1 || m.ToolCalls().Len() != 0 {
		t.Fatal("original mutated")
	}
	if !m.Equal(NewMessage(m.Input())) {
		t.Fatal("roundtrip unequal")
	}
}

func TestPreparedToolResultPreservesDataAndEnvelope(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, {}, []byte("null"), []byte("12.30e+09"), []byte(`"value"`), []byte(`{"text":"hello\n"}`), []byte(" { \"a\": 1 } "), []byte(`{"text":"<>&"}`), []byte(`"\ud800"`), []byte(`{"incomplete":`), {'"', 255, '"'}} {
		source := bytes.Clone(raw)
		result := NewToolResult(ToolResultInput{CallID: "call<>&", Data: raw})
		expected, err := json.Marshal(struct {
			CallID string          `json:"call_id,omitempty"`
			Data   json.RawMessage `json:"data"`
			Error  *ToolError      `json:"error"`
		}{"call<>&", source, nil})
		if err != nil {
			expected, _ = json.Marshal(struct {
				CallID string     `json:"call_id,omitempty"`
				Data   any        `json:"data"`
				Error  *ToolError `json:"error"`
			}{"call<>&", nil, &ToolError{Message: "invalid tool result"}})
		}
		expectedEnvelope := string(expected)
		if result.Envelope() != expectedEnvelope {
			t.Fatalf("envelope mismatch for %q: %q want %q", source, result.Envelope(), expectedEnvelope)
		}
		if result.Data().String() != string(source) || result.Data().Present() != (source != nil) {
			t.Fatalf("data changed: %q", source)
		}
		if result.PreparedEnvelope().String() != expectedEnvelope {
			t.Fatal("prepared envelope differs")
		}
		independently := NewToolResult(ToolResultInput{CallID: "call<>&", Data: source})
		if !result.Equal(independently) {
			t.Fatal("independent result unequal")
		}
		if len(raw) > 0 {
			raw[0] = '!'
		}
		owned := result.Input()
		if len(owned.Data) > 0 {
			owned.Data[0] = '!'
		}
		marshaled, _ := result.Data().MarshalJSON()
		if len(marshaled) > 0 {
			marshaled[0] = '!'
		}
		if result.Data().String() != string(source) || result.Envelope() != expectedEnvelope {
			t.Fatal("mutable data escaped")
		}
		if result.WithCorrelation("native", "tool").Envelope() != expectedEnvelope {
			t.Fatal("correlation changed public envelope")
		}
	}
}

func TestCanonicalToolResultRetainsOnlyPreparedPayload(t *testing.T) {
	raw := json.RawMessage(`{"text":"` + strings.Repeat("a", 1<<20) + `"}`)
	result := NewToolResult(ToolResultInput{CallID: "call", Data: raw})
	if result.envelope.Empty() || result.data.Present() || result.data.String() != "" {
		t.Fatal("canonical result retained raw payload")
	}
	first := []string{}
	for part := range result.PreparedEnvelope().JSONParts() {
		first = append(first, part)
	}
	for _, r := range []ToolResult{result, result.WithCorrelation("native", "tool")} {
		for range 2 {
			i := 0
			for part := range r.PreparedEnvelope().JSONParts() {
				if len(part) > 0 && unsafe.StringData(part) != unsafe.StringData(first[i]) {
					t.Fatal("prepared envelope rebuilt")
				}
				i++
			}
		}
	}
	_ = result.Data()
	_ = result.Envelope()
	if result.data.Present() {
		t.Fatal("inspection populated raw cache")
	}
}

func TestZeroToolResultEquality(t *testing.T) {
	if (ToolResult{}) != NewToolResult(ToolResultInput{}) {
		t.Fatal("empty construction changed zero value equality")
	}
}
