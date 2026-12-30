// Package providertest holds fixtures shared by the provider adapters' tests.
// It imports no adapter, so each adapter's test binary stays vendor-isolated.
package providertest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
)

// Connection returns a direct connection whose key is read from an
// environment variable that is set for the duration of the test.
func Connection(tb testing.TB, key string) provider.ConnectionConfig {
	tb.Helper()
	const name = "ZENLOOP_PROVIDER_TEST_KEY"
	tb.Setenv(name, key)
	return provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: name}}
}

// RoundTripper scripts an HTTP transport with a function.
type RoundTripper func(*http.Request) (*http.Response, error)

// RoundTrip calls f.
func (f RoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// JSONResponse returns a scripted JSON reply to r.
func JSONResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// ToolDefinition freezes a fixture definition. It panics on a schema that JSON
// cannot represent.
func ToolDefinition(input model.ToolDefinitionInput) model.ToolDefinition {
	definition, err := model.NewToolDefinition(input)
	if err != nil {
		panic(err)
	}
	return definition
}

// TextData returns the data of a tool result that holds only text.
func TextData(text string) json.RawMessage {
	data, err := json.Marshal(struct {
		Text string `json:"text"`
	}{text})
	if err != nil {
		panic(err)
	}
	return data
}

// LookupTool returns the tool-loading fixture named name with an open object schema.
func LookupTool(name string, deferred bool) model.ToolDefinition {
	return ToolDefinition(model.ToolDefinitionInput{
		Name: name, Description: "Lookup a case", Parameters: map[string]any{"type": "object"}, Deferred: deferred,
	})
}

// RequireRegion returns definition with a schema that requires a region string.
func RequireRegion(definition model.ToolDefinition) model.ToolDefinition {
	in := definition.Input()
	in.Parameters = map[string]any{
		"type": "object", "properties": map[string]any{"region": map[string]any{"type": "string"}},
		"required": []string{"region"}, "additionalProperties": false,
	}
	return ToolDefinition(in)
}

// ToolRequest decodes the fields of a sent request that tool-loading tests inspect.
type ToolRequest struct {
	Tools      []map[string]any
	Input      []json.RawMessage
	Messages   []json.RawMessage
	ToolChoice json.RawMessage `json:"tool_choice"`
}

// PNG returns a small valid image and the standard base64 of its bytes.
func PNG(tb testing.TB) (model.Image, string) {
	tb.Helper()
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		tb.Fatal(err)
	}
	picture, err := model.NewImage("image/png", encoded.Bytes())
	if err != nil {
		tb.Fatal(err)
	}
	return picture, base64.StdEncoding.EncodeToString(encoded.Bytes())
}
