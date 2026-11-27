package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestToolContentProjectionAndOwnership(t *testing.T) {
	data := json.RawMessage(`{"secret":"binary-data"}`)
	parts := []ContentPart{{Text: "first"}, {Text: "second"}}
	result := NewToolResult(ToolResultInput{CallID: "call", Name: "remote", Data: data, Content: parts, Error: &ToolError{Message: "partial failure"}})
	data[0] = '['
	parts[0].Text = "changed"
	editable := result.Content()
	editable[0].Text = "changed again"
	projected := result.PreparedEnvelope().String()
	if strings.Contains(projected, "binary-data") || !strings.HasPrefix(projected, "first\nsecond") || !strings.Contains(projected, "partial failure") || !strings.Contains(projected, "call") {
		t.Fatalf("incorrect projection: %s", projected)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var restored ToolResult
	if err = json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	if !result.Equal(restored) || restored.Data().String() != `{"secret":"binary-data"}` || restored.Envelope() != projected {
		t.Fatalf("result did not round trip: %s", encoded)
	}
}

func TestToolContentAbsentAndExplicitEmpty(t *testing.T) {
	data := json.RawMessage(`{"secret":"hidden"}`)
	absent := NewToolResult(ToolResultInput{Data: data})
	if !strings.Contains(absent.Envelope(), "hidden") {
		t.Fatal("absent content lost JSON rendering")
	}
	empty := NewToolResult(ToolResultInput{Data: data, Content: []ContentPart{}})
	if empty.Envelope() != "" || empty.Content() == nil {
		t.Fatalf("explicit empty content leaked: %s", empty.Envelope())
	}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	var restored ToolResult
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Content() == nil || restored.Envelope() != "" || !restored.Equal(empty) {
		t.Fatalf("empty content lost: %s", raw)
	}
}

func TestBackgroundResultRetentionIsDurable(t *testing.T) {
	result := NewToolResult(ToolResultInput{CallID: "background", Name: "remote", Data: json.RawMessage(`{"secret":"retained"}`), Content: []ContentPart{{Text: "visible"}}})
	message := NewMessage(MessageInput{Role: User, Text: "visible", BackgroundResults: []ToolResult{result}})
	raw, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	var restored Message
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if !message.Equal(restored) || restored.BackgroundResults().Len() != 1 || !restored.BackgroundResults().At(0).Equal(result) {
		t.Fatalf("background retention lost: %s", raw)
	}
	input := restored.Input()
	input.BackgroundResults[0] = ToolResult{}
	if restored.BackgroundResults().At(0).Data().String() != `{"secret":"retained"}` {
		t.Fatal("background result order was mutable")
	}
}
