package providerutil_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

func TestPortableHistoryPairsAndOwnership(t *testing.T) {
	native := model.NewReplay("test", "model", "endpoint", nil)
	call := func(id string) model.Message {
		return model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: "echo", Arguments: json.RawMessage(`{"n":1}`)})}})
	}
	result := func(id string) model.Message {
		return model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: id, Data: json.RawMessage("{\"text\":\"result\"}")})}})
	}
	first := call("zl_2_0")
	{
		input := first.Input()
		input.Replay = native
		first = model.NewMessage(input)
	}
	history := []model.Message{first, result("zl_2_0"), call("unsafe|id"), result("unsafe|id"), call("unsafe|id"), result("unsafe|id")}
	before := slices.Clone(history)
	out, err := providerutil.PortableHistory(model.NewList(history), func(data model.Replay) bool { return data.Equal(native) })
	if err != nil {
		t.Fatal(err)
	}
	if !out[0].Replay().Equal(native) || out[0].ToolCalls().At(0).ID() != "zl_2_0" {
		t.Fatal("compatible replay changed")
	}
	if out[2].ToolCalls().At(0).ID() != out[3].ToolResults().At(0).CallID() || out[4].ToolCalls().At(0).ID() != out[5].ToolResults().At(0).CallID() || out[2].ToolCalls().At(0).ProviderID() == out[4].ToolCalls().At(0).ProviderID() {
		t.Fatal("tool pairing or uniqueness lost")
	}
	if out[2].ToolCalls().At(0).ProviderID() != "zl_2_0_1" {
		t.Fatal("normalized ID collided with native ID")
	}
	if out[2].ToolCalls().At(0).ProviderID() != out[3].ToolResults().At(0).ProviderID() || out[4].ToolCalls().At(0).ProviderID() != out[5].ToolResults().At(0).ProviderID() {
		t.Fatal("transport IDs do not match")
	}
	if out[3].ToolResults().At(0).Name() != "echo" {
		t.Fatal("missing result name was not recovered")
	}
	if !reflect.DeepEqual(history, before) {
		t.Fatal("source history mutated")
	}
	for _, bad := range [][]model.Message{
		{call("x")},
		{call("x"), model.NewMessage(model.MessageInput{Role: model.User, Text: "interrupt"})},
		{call("x"), result("wrong")},
		{call("x"), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "x", Name: "wrong"})}})},
		{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "x", Name: "echo", Arguments: json.RawMessage(`{}`)}), model.NewToolCall(model.ToolCallInput{ID: "x", Name: "echo", Arguments: json.RawMessage(`{}`)})}}), result("x")},
		{call("x"), result("x"), result("x")},
		{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "x", Name: "echo", Arguments: json.RawMessage(`{}`)}), model.NewToolCall(model.ToolCallInput{ID: "y", Name: "echo", Arguments: json.RawMessage(`{}`)})}}), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "x"}), model.NewToolResult(model.ToolResultInput{CallID: "x"})}})},
		{model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "text"}), result("orphan")},
		{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "x", Name: "echo", Arguments: json.RawMessage(`[]`)})}}), result("x")},
	} {
		if _, err := providerutil.PortableHistory(model.NewList(bad), func(model.Replay) bool { return false }); err == nil {
			t.Errorf("accepted invalid foreign tool history: %+v", bad)
		}
	}
}

func TestNativeCorrelationIsPerExchange(t *testing.T) {
	native := model.NewReplay("test", "model", "endpoint", nil)
	var history []model.Message
	for _, id := range []string{"echo-calm-blue-otter-1", "echo-brave-red-fox-2"} {
		history = append(history, model.NewMessage(model.MessageInput{Role: model.Assistant, Replay: native, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, ProviderID: "native-reused", Name: "echo", Arguments: json.RawMessage(`{}`)})}}), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: id, ProviderID: "stale", Data: json.RawMessage(`{}`)})}}))
	}
	before := slices.Clone(history)
	out, err := providerutil.PortableHistory(model.NewList(history), func(data model.Replay) bool { return data.Equal(native) })
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(out); i += 2 {
		if !out[i].Replay().Equal(native) || out[i].ToolCalls().At(0).ID() != before[i].ToolCalls().At(0).ID() || out[i+1].ToolResults().At(0).ProviderID() != "native-reused" || out[i+1].ToolResults().At(0).CallID() != before[i].ToolCalls().At(0).ID() {
			t.Fatalf("incorrect exchange: %+v", out[i:i+2])
		}
	}
	if !reflect.DeepEqual(history, before) {
		t.Fatal("mutated history")
	}
	duplicate := slices.Clone(history[:2])
	{
		input := duplicate[0].Input()
		input.ToolCalls = append(input.ToolCalls, input.ToolCalls[0])
		duplicate[0] = model.NewMessage(input)
	}
	if _, err := providerutil.PortableHistory(model.NewList(duplicate), func(data model.Replay) bool { return data.Equal(native) }); err == nil {
		t.Fatal("accepted duplicate public call IDs")
	}
}

func TestNativeBatchCorrelatesReorderedResultsByPublicID(t *testing.T) {
	native := model.NewReplay("test", "model", "endpoint", nil)
	history := []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, Replay: native, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "read-calm-blue-otter-1", ProviderID: "native-read", Name: "read", Arguments: json.RawMessage(`{}`)}), model.NewToolCall(model.ToolCallInput{ID: "write-brave-red-fox-2", ProviderID: "native-write", Name: "write", Arguments: json.RawMessage(`{}`)})}}), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "write-brave-red-fox-2"}), model.NewToolResult(model.ToolResultInput{CallID: "read-calm-blue-otter-1"})}})}
	before := slices.Clone(history)
	out, err := providerutil.PortableHistory(model.NewList(history), func(data model.Replay) bool { return data.Equal(native) })
	if err != nil {
		t.Fatal(err)
	}
	results := out[1].ToolResults()
	for i, want := range []struct{ id, native, name string }{{"write-brave-red-fox-2", "native-write", "write"}, {"read-calm-blue-otter-1", "native-read", "read"}} {
		if results.At(i).CallID() != want.id || results.At(i).ProviderID() != want.native || results.At(i).Name() != want.name {
			t.Fatalf("result %d: %+v", i, results.At(i))
		}
	}
	if !reflect.DeepEqual(history, before) {
		t.Fatal("source history mutated")
	}
}
