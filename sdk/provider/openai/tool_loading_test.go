package openai_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func hostedSearchModel(t *testing.T, httpClient *http.Client) model.Model {
	t.Helper()
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: httpClient},
		openai.ModelConfig{Model: "gpt-6-luna", Discovery: model.ToolDiscoveryProvider})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestResponsesReplacesExistingInlineSchemaAtItsTurn(t *testing.T) {
	var sent []providertest.ToolRequest
	client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		var body providertest.ToolRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		sent = append(sent, body)
		if strings.HasSuffix(r.URL.Path, "tokens") {
			return providertest.JSONResponse(r, http.StatusOK, `{"input_tokens":7}`), nil
		}
		return providertest.JSONResponse(r, http.StatusOK, `{"status":"completed","output":[]}`), nil
	})}
	m := hostedSearchModel(t, client)
	first := providertest.LookupTool("lookup", false)
	deferTool := providertest.LookupTool("hosted", true)
	updated := providertest.RequireRegion(first)
	base := model.RequestInput{
		Tools:    []model.ToolDefinition{first, deferTool},
		Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "Before replacement"})},
	}
	if _, err := m.Generate(t.Context(), model.NewRequest(base)); err != nil {
		t.Fatal(err)
	}
	base.ActiveTools = []model.ToolDefinition{updated, deferTool}
	base.ToolUpdates = []model.ToolUpdate{{BeforeMessage: 1, Added: model.NewList([]model.ToolDefinition{updated})}}
	prepared, err := model.PrepareRequest(t.Context(), m, model.NewRequest(base), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prepared.TokenCount(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Generate(t.Context(), prepared.Request()); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 3 || !reflect.DeepEqual(sent[1], sent[2]) {
		t.Fatalf("counting and generation differ: %v", sent)
	}
	if len(sent[0].Tools) != 2 || sent[0].Tools[0]["name"] != "hosted" ||
		!reflect.DeepEqual(sent[0].Tools, sent[2].Tools) {
		t.Fatalf("unexpected hosted catalog: %+v", sent[2].Tools)
	}
	if len(sent[2].Input) != 4 || !reflect.DeepEqual(sent[0].Input, sent[2].Input[:2]) ||
		!strings.Contains(string(sent[2].Input[2]), "Other permitted tools previously declared remain available") ||
		!strings.Contains(string(sent[2].Input[3]), `"required":["region"]`) ||
		!strings.Contains(string(sent[2].Input[3]), `"name":"lookup"`) {
		t.Fatalf("replacement was not appended after the original prefix: %s", sent[2].Input)
	}
}

func TestResponsesInlineUpdatesKeepDeferredSearchLocal(t *testing.T) {
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(t, "test")},
		openai.ModelConfig{Model: "gpt-6.2-sol", Options: openai.Options{NativeToolLoading: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !model.ToolLoadingCapabilitiesOf(m).InlineUpdates || model.HostedDeferredSearch(m) {
		t.Fatal("Responses inline updates must keep tool discovery local")
	}
}

func TestResponsesRemovalRejectsImpossibleToolChoiceBeforeDispatch(t *testing.T) {
	for _, forced := range []openai.ToolChoice{{Type: "required"}, {Type: "function", Name: "lookup"}} {
		t.Run(forced.Type, func(t *testing.T) {
			var sent int
			transport := providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				sent++
				return providertest.JSONResponse(r, http.StatusOK, `{"status":"completed","output":[]}`), nil
			})
			m, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: &http.Client{Transport: transport}},
				openai.ModelConfig{Model: "gpt-6.2-sol", Options: openai.Options{NativeToolLoading: true, ToolChoice: &forced}})
			if err != nil {
				t.Fatal(err)
			}
			req := model.NewRequest(model.RequestInput{
				Tools:       []model.ToolDefinition{providertest.LookupTool("lookup", false)},
				ActiveTools: []model.ToolDefinition{},
				ToolUpdates: []model.ToolUpdate{{Removed: model.NewList([]string{"lookup"})}},
			})
			if _, err := m.Generate(t.Context(), req); err == nil {
				t.Fatal("dispatched a request that requires a removed function")
			}
			if _, err := m.CountInputTokens(t.Context(), req); err == nil || sent != 0 {
				t.Fatalf("invalid tool choice yielded %d HTTP requests and error %v", sent, err)
			}
		})
	}
}
