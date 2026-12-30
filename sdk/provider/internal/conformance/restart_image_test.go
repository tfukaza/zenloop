package conformance_test

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
)

// TestPrefixRestartKeepsNativeToolResultImage omits OpenRouter and Inception,
// which have no native tool loading and therefore no prefix restart. Google
// moves rebuilt images into user input; TestGeminiPrefixRestartKeepsToolResultImage
// in sdk/provider/google covers it.
func TestPrefixRestartKeepsNativeToolResultImage(t *testing.T) {
	screenshot, encoded := providertest.PNG(t)
	user := model.NewMessage(model.MessageInput{Role: model.User, Text: "Capture the screen"})
	call := model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{
		model.NewToolCall(model.ToolCallInput{ID: "call", Name: "capture", Arguments: json.RawMessage("{}")}),
	}})
	result := model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{
		model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "capture", Content: []model.ContentPart{{Text: "captured"}, {Image: screenshot}}}),
	}})
	capture := providertest.LookupTool("capture", false)
	lookup := providertest.LookupTool("lookup", true)
	for _, tc := range []struct {
		vendor, reply string
		input         model.RequestInput
		resultImages  func(t *testing.T, body []byte) []string
	}{
		{
			vendor: "anthropic", reply: `{"stop_reason":"end_turn","content":[]}`,
			input: model.RequestInput{
				Messages: []model.Message{user, call, result, model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})},
				Tools:    []model.ToolDefinition{capture}, ActiveTools: []model.ToolDefinition{capture, providertest.LookupTool("addition", false)},
				ToolUpdates: []model.ToolUpdate{{BeforeMessage: 4, Added: model.NewList([]model.ToolDefinition{providertest.LookupTool("addition", false)})}},
			},
			resultImages: func(t *testing.T, body []byte) []string {
				var wire struct {
					Messages []struct {
						Content []struct {
							Type    string
							Content []struct {
								Type   string
								Source struct{ Data string }
							}
						}
					}
				}
				if err := json.Unmarshal(body, &wire); err != nil {
					t.Fatal(err)
				}
				var images []string
				for _, message := range wire.Messages {
					for _, block := range message.Content {
						for _, part := range block.Content {
							if block.Type == "tool_result" && part.Type == "image" {
								images = append(images, part.Source.Data)
							}
						}
					}
				}
				return images
			},
		},
		{
			vendor: "openai", reply: `{"status":"completed","output":[]}`,
			input: model.RequestInput{
				Messages: []model.Message{user, call, result, model.NewMessage(model.MessageInput{Role: model.User, Text: "Look up the newer record"})},
				Tools:    []model.ToolDefinition{capture, lookup}, ActiveTools: []model.ToolDefinition{capture, providertest.RequireRegion(lookup)},
				ToolUpdates: []model.ToolUpdate{{BeforeMessage: 4, Added: model.NewList([]model.ToolDefinition{providertest.RequireRegion(lookup)})}},
			},
			resultImages: func(t *testing.T, body []byte) []string {
				var wire struct {
					Input []struct {
						Type   string
						Output json.RawMessage
					}
				}
				if err := json.Unmarshal(body, &wire); err != nil {
					t.Fatal(err)
				}
				var images []string
				for _, item := range wire.Input {
					var parts []struct {
						Type     string
						ImageURL string `json:"image_url"`
					}
					if item.Type != "function_call_output" || json.Unmarshal(item.Output, &parts) != nil {
						continue
					}
					for _, part := range parts {
						if part.Type == "input_image" {
							images = append(images, strings.TrimPrefix(part.ImageURL, "data:image/png;base64,"))
						}
					}
				}
				return images
			},
		},
	} {
		t.Run(tc.vendor, func(t *testing.T) {
			var sent [][]byte
			client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				sent = append(sent, body)
				return providertest.JSONResponse(r, http.StatusOK, tc.reply), nil
			})}
			m := bindToolLoadingModel(t, tc.vendor, "server", true, client)
			prepared, err := model.PrepareRequest(t.Context(), m, model.NewRequest(tc.input), true)
			if err != nil {
				t.Fatal(err)
			}
			if restarted, _ := prepared.ToolPrefixRestart(); !restarted {
				t.Fatal("tool change did not restart the prefix")
			}
			if _, err := m.Generate(t.Context(), prepared.Request()); err != nil {
				t.Fatal(err)
			}
			if len(sent) != 1 {
				t.Fatalf("requests = %d", len(sent))
			}
			if images := tc.resultImages(t, sent[0]); !slices.Equal(images, []string{encoded}) || strings.Count(string(sent[0]), encoded) != 1 {
				t.Fatalf("native tool result images = %d, want the original once: %s", len(images), sent[0])
			}
		})
	}
}
