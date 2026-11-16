package main

import (
	"context"
	"encoding/json"
	"github.com/tfukaza/zenloop/sdk/credential"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/experiments/pagination"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func TestLocalProviderFollowsToolResult(t *testing.T) {
	tracker := &tracker{maxPages: 1}
	server := httptest.NewServer(http.HandlerFunc(tracker.serve))
	defer server.Close()
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: server.URL, Credential: credential.Config{Source: credential.None}}}, HTTPClient: server.Client()}, openai.ModelConfig{Model: "pagination-local"})
	if err != nil {
		t.Fatal(err)
	}
	messages := []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "page through fixture"})}
	first, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{Messages: messages}))
	if err != nil {
		t.Fatal(err)
	}
	if first.StopReason != model.ToolCalls || first.Message.ToolCalls().Len() != 1 {
		t.Fatalf("first response: %+v", first)
	}
	call := first.Message.ToolCalls().At(0)
	if call.Name() != "page" || call.Arguments().String() != `{"cursor":""}` {
		t.Fatalf("call: %+v", call)
	}
	tracker.result.Pages = 1
	tracker.last = pagination.Page{Entries: []pagination.Entry{{Path: "a", Line: 1, Text: "hit"}}}
	raw, _ := json.Marshal(tracker.last)
	messages = append(messages, first.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: call.ID(), ProviderID: call.ID(), Name: call.Name(), Data: raw})}}))
	last, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{Messages: messages}))
	if err != nil {
		t.Fatal(err)
	}
	if last.StopReason != model.Complete || last.Message.Text() != "done" || tracker.result.ModelCalls != 2 || tracker.result.HTTPRequests != 2 || tracker.result.HTTPBytes <= 0 {
		t.Fatalf("result: %+v counters %+v", last, tracker.result)
	}
}
func TestLocalProviderRejectsWrongHistory(t *testing.T) {
	for _, body := range []string{`{"input":[]}`, `{"input":[{"type":"function_call_output","output":"{\"data\":{\"entries\":[]},\"error\":null}"}]}`} {
		tracker := &tracker{maxPages: 2, result: agentResult{Pages: 1, ModelCalls: 1}, last: pagination.Page{Entries: []pagination.Entry{{Path: "a", Text: "hit"}}}}
		response := httptest.NewRecorder()
		tracker.serve(response, httptest.NewRequest("POST", "/responses", strings.NewReader(body)))
		if response.Code != http.StatusBadRequest || tracker.result.ModelCalls != 1 {
			t.Fatalf("wrong request accepted: %d", response.Code)
		}
	}
}
