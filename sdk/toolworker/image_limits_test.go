package toolworker

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type imagePayloadFixture struct{ image model.Image }

func (imagePayloadFixture) Definition() tool.Definition {
	return tool.Definition{Name: "image_payload", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}
func (f imagePayloadFixture) Execute(_ tool.Context, b json.RawMessage) (tool.Result, error) {
	var in struct {
		Size int `json:"size"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return tool.Result{}, err
	}
	return tool.Result{Data: json.RawMessage(`{}`), Content: []model.ContentPart{{Image: f.image}, {Text: strings.Repeat("x", in.Size)}}}, nil
}
func TestWorkerNegotiatedImagePayloadBounds(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	im, err := model.NewImage("image/png", buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	source := imagePayloadFixture{im}
	for _, tc := range []struct {
		name           string
		client, server int
	}{{"default", 0, 0}, {"client lower", 4096, 8192}, {"server lower", 8192, 4096}, {"above old frame", 10 << 20, 11 << 20}} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint, pki := fixture(t, []tool.Tool{source}, Limits{MaxPayloadBytes: tc.server})
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			client, err := Dial(ctx, ClientConfig{Endpoint: endpoint, TLS: pki.client, Tools: []tool.Tool{source}, MaxPayloadBytes: tc.client})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := client.Close(ctx); err != nil {
					t.Error(err)
				}
			})
			limit := tc.client
			if limit == 0 {
				limit = 1 << 20
			}
			server := tc.server
			if server == 0 {
				server = 1 << 20
			}
			limit = min(limit, server)
			empty, _ := source.Execute(tool.Context{}, json.RawMessage(`{"size":0}`))
			encoded, _ := json.Marshal(empty.Content)
			filling := limit - len(empty.Data) - len(encoded)
			registry, err := tool.NewRegistry(client.Tools())
			if err != nil {
				t.Fatal(err)
			}
			invoke := func(n int) (tool.Result, error) {
				args, _ := json.Marshal(map[string]int{"size": n})
				return registry.Invoke(tool.Context{Context: ctx}, model.NewToolCall(model.ToolCallInput{Name: "image_payload", Arguments: args}))
			}
			at, err := invoke(filling)
			if err != nil || len(at.Content) != 2 || !bytes.Equal(at.Content[0].Image.Bytes(), im.Bytes()) || len(at.Content[1].Text) != filling {
				t.Fatalf("exact cap result lost: parts=%d err=%v", len(at.Content), err)
			}
			if _, err = invoke(filling + 1); err == nil {
				t.Fatal("accepted result one byte over negotiated cap")
			}
			if small, err := invoke(1); err != nil || len(small.Content) != 2 || small.Content[1].Text != "x" {
				t.Fatalf("oversize poisoned session: %v", err)
			}
		})
	}
}

func TestPayloadLimitConfiguration(t *testing.T) {
	for _, n := range []int{-1, int(^uint(0) >> 1)} {
		if _, err := payloadLimit(n); err == nil {
			t.Fatalf("accepted invalid limit %d", n)
		}
	}
}
