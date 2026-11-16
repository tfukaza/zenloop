package provider_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestExplicitContextResetPreservesVisibleToolExchange(t *testing.T) {
	for _, adapter := range historyAdapters(t) {
		t.Run(adapter.name, func(t *testing.T) {
			received := make(chan []byte, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				received <- body
				fmt.Fprint(w, adapter.response)
			}))
			defer server.Close()
			client, err := adapter.newModel("configured", server.URL)
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "old context"})}}))
			if err != nil {
				t.Fatal(err)
			}
			<-received
			{
				input := response.Message.Input()
				call := input.ToolCalls[0]
				input.ToolCalls[0] = call.WithIdentity("echo-calm-blue-otter-1", call.ID())
				response.Message = model.NewMessage(input)
			}
			history := []model.Message{response.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "echo-calm-blue-otter-1", Name: "echo", Data: []byte(`{"text":"result"}`)})}})}
			before := slices.Clone(history)
			reset, err := client.(model.ContextResetter).ResetContext(t.Context(), history)
			if adapter.name == "google" {
				if err == nil {
					t.Fatal("discarded required native thoughts")
				}
				if !reflect.DeepEqual(before, history) {
					t.Fatal("failed reset mutated replay")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, history) || reset[0].ToolCalls().At(0).ID() != before[0].ToolCalls().At(0).ID() || !reflect.DeepEqual(reset[1].ToolResults(), before[1].ToolResults()) {
				t.Fatal("reset damaged original or tool relationships")
			}
			messages := append([]model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "new checkpoint"})}, reset...)
			if _, err := client.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: messages})); err != nil {
				t.Fatal(err)
			}
			wire := <-received
			assertEnvelopeIDs(t, wire, "echo-calm-blue-otter-1")
			if call, result := portableIDs(t, wire, adapter.name); call == "" || call != result {
				t.Fatalf("reset broke correlation: %q %q", call, result)
			}
			if !bytes.Contains(wire, []byte("visible answer")) || !bytes.Contains(wire, []byte("result")) || !bytes.Contains(wire, []byte("9007199254740993")) || bytes.Contains(wire, []byte("never-transfer")) || bytes.Contains(wire, []byte("private-thought")) {
				t.Fatalf("unsafe reset request: %s", wire)
			}
			if _, err := client.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: append([]model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "old context"})}, history...)})); err != nil {
				t.Fatal(err)
			}
			original := <-received
			if adapter.name != "inception" && !bytes.Contains(original, []byte("never-transfer")) {
				t.Fatal("reset mutated original native replay")
			}
		})
	}
}
