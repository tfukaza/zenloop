package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/work"
)

func TestUsageAggregationAndSnapshots(t *testing.T) {
	seven := int64(7)
	u := Usage{}
	u.Add(Usage{})
	if u.ReasoningTokens != nil {
		t.Fatal("unknown count became zero")
	}
	u.Add(Usage{ReasoningTokens: &seven, TotalTokens: 10})
	u.Add(Usage{ReasoningTokens: &seven, TotalTokens: 10})
	if *u.ReasoningTokens != 14 || u.TotalTokens != 20 || seven != 7 {
		t.Fatal(u)
	}
	clone := u.Clone()
	*clone.ReasoningTokens = 0
	if *u.ReasoningTokens != 14 {
		t.Fatal("clone aliases count")
	}
}

func TestImmutableMessageConstructionAndInputs(t *testing.T) {
	args := json.RawMessage(`{"value":9007199254740993}`)
	data := json.RawMessage(`{"text":"result"}`)
	failure := &ToolError{Message: "partial"}
	info := &work.Info{ID: "work", Status: work.Completed}
	call := NewToolCall(ToolCallInput{ID: "call", Name: "echo", Arguments: args})
	result := NewToolResult(ToolResultInput{CallID: "call", Name: "echo", Data: data, Error: failure, Work: info})
	blocks := []JSON{NewJSON([]byte(`{"thought_signature":"opaque","number":1.2300e+09,"future":true}`))}
	replay := NewReplay("provider", "model", "endpoint", blocks)
	input := MessageInput{Role: Assistant, Text: "answer", Reasoning: []string{"summary"}, ToolCalls: []ToolCall{call}, ToolResults: []ToolResult{result}, Replay: replay}
	original := NewMessage(input)
	args[0], data[0] = '[', '['
	failure.Message = "changed"
	info.Status = work.Failed
	blocks[0] = JSON{}
	input.Reasoning[0] = "changed"
	input.ToolCalls[0] = ToolCall{}
	input.ToolResults[0] = ToolResult{}
	editable := original.Input()
	editable.Reasoning[0] = "changed"
	editable.ToolCalls[0] = ToolCall{}
	editable.ToolResults[0] = ToolResult{}
	callInput := call.Input()
	callInput.Arguments[0] = '['
	resultInput := result.Input()
	resultInput.Data[0] = '['
	resultInput.Error.Message = "changed"
	resultInput.Work.Status = work.Failed
	if original.Text() != "answer" || original.Reasoning().At(0) != "summary" || original.ToolCalls().At(0).Arguments().String() != `{"value":9007199254740993}` || original.ToolResults().At(0).Data().String() != `{"text":"result"}` || result.Error().Message != "partial" || result.Work().Status != work.Completed || original.Replay().Blocks().At(0).String() != `{"thought_signature":"opaque","number":1.2300e+09,"future":true}` {
		t.Fatal("mutable construction data escaped")
	}
	if !original.Equal(NewMessage(original.Input())) {
		t.Fatal("input round trip changed message")
	}
}

func TestImmutableRequestsAndSchemaInputs(t *testing.T) {
	parameters := map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}}}
	definition, err := NewToolDefinition(ToolDefinitionInput{Name: "echo", Parameters: parameters})
	if err != nil {
		t.Fatal(err)
	}
	messages := []Message{NewMessage(MessageInput{Role: User, Text: "first"})}
	tools := []ToolDefinition{definition}
	request := NewRequest(RequestInput{SystemPrompt: "system", Messages: messages, Tools: tools})
	messages[0] = Message{}
	tools[0] = ToolDefinition{}
	parameters["type"] = "array"
	editable := request.Input()
	editable.Messages[0] = Message{}
	editable.Tools[0] = ToolDefinition{}
	schema := definition.Input()
	schema.Parameters["properties"].(map[string]any)["value"].(map[string]any)["type"] = "number"
	if request.Messages().At(0).Text() != "first" || request.Tools().At(0).Name() != "echo" || !strings.Contains(definition.Parameters().String(), `"type":"string"`) {
		t.Fatal("request or schema mutated")
	}
	if _, err := NewToolDefinition(ToolDefinitionInput{Parameters: map[string]any{"invalid": func() {}}}); err == nil {
		t.Fatal("accepted non-JSON schema")
	}
	var empty Request
	if empty.Messages().Len() != 0 || empty.Tools().Len() != 0 {
		t.Fatal("zero request not empty")
	}
	if !(Message{}).Equal(NewMessage(MessageInput{})) {
		t.Fatal("zero message differs from empty input")
	}
}

func TestRequestOnlyMessageBoundary(t *testing.T) {
	first := NewMessage(MessageInput{Role: User, Text: "retained"})
	notice := NewMessage(MessageInput{Role: User, Text: "temporary"})
	for _, tc := range []struct {
		name                string
		messages, temporary []Message
	}{
		{name: "empty"},
		{name: "retained", messages: []Message{first}},
		{name: "temporary", temporary: []Message{notice}},
		{name: "both", messages: []Message{first}, temporary: []Message{notice}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := RequestInput{SystemPrompt: "system", Messages: tc.messages, RequestOnlyMessages: tc.temporary}
			r := NewRequest(input)
			if r.Messages().Len() != len(tc.messages)+len(tc.temporary) || r.RequestOnlyMessages().Len() != len(tc.temporary) {
				t.Fatal("wrong message grouping")
			}
			for i, m := range append(append([]Message(nil), tc.messages...), tc.temporary...) {
				if !r.Messages().At(i).Equal(m) {
					t.Fatal("wrong flattened order")
				}
			}
			editable := r.Input()
			if len(editable.Messages) != len(tc.messages) || len(editable.RequestOnlyMessages) != len(tc.temporary) || !r.Equal(NewRequest(editable)) {
				t.Fatal("round trip lost boundary")
			}
			flattened := editable
			flattened.Messages = append(flattened.Messages, flattened.RequestOnlyMessages...)
			flattened.RequestOnlyMessages = nil
			if len(tc.temporary) > 0 && r.Equal(NewRequest(flattened)) {
				t.Fatal("equality ignored temporary classification")
			}
			for i := range input.Messages {
				input.Messages[i] = Message{}
			}
			for i := range input.RequestOnlyMessages {
				input.RequestOnlyMessages[i] = Message{}
			}
			for i := range editable.Messages {
				editable.Messages[i] = Message{}
			}
			for i := range editable.RequestOnlyMessages {
				editable.RequestOnlyMessages[i] = Message{}
			}
			if len(tc.temporary) > 0 && !r.RequestOnlyMessages().At(0).Equal(notice) {
				t.Fatal("temporary message order aliases input")
			}
			if len(tc.messages) > 0 && !r.Messages().At(0).Equal(first) {
				t.Fatal("retained message order aliases input")
			}
		})
	}
	if !(Request{}).Equal(NewRequest(RequestInput{})) || (Request{}).RequestOnlyMessages().Len() != 0 {
		t.Fatal("zero request differs from empty request")
	}
}

func TestImmutableJSONPreservesSyntaxAndOwnership(t *testing.T) {
	raw := []byte(`{"integer":9007199254740993,"decimal":1.2300e+09,"future":"中文\n"}`)
	value := NewJSON(raw)
	raw[0] = '['
	expected := `{"integer":9007199254740993,"decimal":1.2300e+09,"future":"中文\n"}`
	encoded, err := value.MarshalJSON()
	if err != nil || string(encoded) != expected {
		t.Fatalf("JSON %s %v", encoded, err)
	}
	encoded[0] = '['
	if value.String() != expected {
		t.Fatal("JSON mutable escape")
	}
	if !NewJSON(nil).Equal(JSON{}) || NewJSON(nil).Present() || !NewJSON([]byte{}).Present() {
		t.Fatal("nil and empty conflated")
	}
	if allocations := testing.AllocsPerRun(100, func() { _ = value.Len(); _ = value.String(); _ = value.Equal(value) }); allocations != 0 {
		t.Fatalf("inspection allocated %v", allocations)
	}
}

func TestToolEnvelopePreservesStructuredNumbersAndOwnership(t *testing.T) {
	data := json.RawMessage(`{"integer":9007199254740993,"decimal":1.2300e+09,"empty":{},"nullable":null}`)
	result := NewToolResult(ToolResultInput{Data: data, Error: &ToolError{Message: "partial"}})
	expected := `{"data":{"integer":9007199254740993,"decimal":1.2300e+09,"empty":{},"nullable":null},"error":{"message":"partial"}}`
	if result.Envelope() != expected {
		t.Fatalf("result normalized or double encoded: %s", result.Envelope())
	}
	owned := result.Input()
	owned.Data[0] = 'x'
	owned.Error.Message = "changed"
	if result.Envelope() != expected {
		t.Fatal("result clone aliases retained data")
	}
}

func TestToolCorrelationIsNotPublicJSON(t *testing.T) {
	const public = "echo-calm-blue-otter-1"
	call := NewToolCall(ToolCallInput{ID: public, ProviderID: "native-secret", Name: "echo", Arguments: json.RawMessage(`{}`)})
	result := NewToolResult(ToolResultInput{CallID: public, ProviderID: "native-secret", Name: "echo", Data: json.RawMessage(`{}`)})
	for _, value := range []any{call, result} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "native-secret") || !strings.Contains(string(raw), public) {
			t.Fatalf("incorrect public JSON: %s", raw)
		}
	}
	for _, data := range []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(`invalid`)} {
		input := result.Input()
		input.Data = data
		result = NewToolResult(input)
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal([]byte(result.Envelope()), &envelope); err != nil {
			t.Fatal(err)
		}
		var id string
		if err := json.Unmarshal(envelope["call_id"], &id); err != nil || id != public {
			t.Fatalf("lost public identity in envelope %s", result.Envelope())
		}
	}
}

func TestSchemaInputRoundtripPreservesNumbers(t *testing.T) {
	definition, err := NewToolDefinition(ToolDefinitionInput{Name: "numeric", Parameters: map[string]any{"minimum": json.Number("9007199254740993"), "multipleOf": json.Number("1.2300e+09")}, OutputSchema: map[string]any{"maximum": json.Number("9007199254740995")}})
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, err := NewToolDefinition(definition.Input())
	if err != nil {
		t.Fatal(err)
	}
	if !definition.Parameters().Equal(rebuilt.Parameters()) || !definition.OutputSchema().Equal(rebuilt.OutputSchema()) {
		t.Fatalf("schema numbers changed: %s to%s", definition.Parameters().String(), rebuilt.Parameters().String())
	}
}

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
