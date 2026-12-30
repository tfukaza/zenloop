package toolworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/toolworker/internal/wire"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestHostRejectsAdversarialOutput(t *testing.T) {
	for _, data := range []string{`{"text":1}`, `{"data":{"text":1}}`, `{`, `{"text":"x"} {}`, strings.Repeat("x", (1<<20)+1)} {
		t.Run(fmt.Sprint(len(data)), func(t *testing.T) {
			p := certificates(t)
			endpoint := adversarialEndpoint(t, p, &adversary{data: []byte(data)})
			c := dial(t, endpoint, p.client, []tool.Tool{echoTool(func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				t.Fatal("local implementation ran")
				return nil, nil
			})})
			if _, err := invoke(t, c, `{"text":"input"}`); err == nil {
				t.Fatal("adversarial output accepted")
			}
		})
	}
}

func TestPayloadBoundariesAndDeadline(t *testing.T) {
	t.Run("arguments and output", func(t *testing.T) {
		var calls atomic.Int32
		worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { calls.Add(1); return b, nil })
		endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
		c := dial(t, endpoint, p.client, []tool.Tool{worker})
		raw := []byte(`{"text":"` + strings.Repeat("x", (1<<20)-11) + `"}`)
		if len(raw) != 1<<20 {
			t.Fatal("fixture size incorrect")
		}
		response, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "exact", Tool: "echo", Arguments: raw})
		var result tool.Result
		decodeErr := json.Unmarshal(response.GetData(), &result)
		if err != nil || decodeErr != nil || !bytes.Equal(result.Data, raw) {
			t.Fatalf("exact boundary: %v", err)
		}
		raw = append(raw, ' ')
		if _, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "over", Tool: "echo", Arguments: raw}); status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("over boundary: %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("oversized handler entered %d", calls.Load())
		}
	})
	t.Run("oversized output", func(t *testing.T) {
		var effects atomic.Int32
		worker := echoTool(func(_ tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			effects.Add(1)
			return tool.Text(strings.Repeat("x", 1<<20)), nil
		})
		endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
		c := dial(t, endpoint, p.client, []tool.Tool{worker})
		if _, err := invoke(t, c, `{"text":"small"}`); status.Code(errors.Unwrap(err)) != codes.ResourceExhausted {
			t.Fatalf("oversized result: %v", err)
		} else {
			var unknown *InvocationError
			if !errors.As(err, &unknown) || !unknown.OutcomeUnknown || effects.Load() != 1 {
				t.Fatalf("mutation outcome=%v effects=%d", err, effects.Load())
			}
		}
	})
	t.Run("deadline releases capacity", func(t *testing.T) {
		var calls atomic.Int32
		worker := echoTool(func(ctx tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			calls.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		endpoint, p := fixture(t, []tool.Tool{worker}, Limits{ExecutionTimeout: 30 * time.Millisecond, MaxConcurrentExecutions: 1})
		c := dial(t, endpoint, p.client, []tool.Tool{worker})
		for _, id := range []string{"deadline-first", "deadline-next"} {
			_, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: id, Tool: "echo", Arguments: []byte(`{"text":"x"}`)})
			if status.Code(err) != codes.DeadlineExceeded {
				t.Fatalf("%v must enter handler and time out: %v", id, err)
			}
			state, err := c.Execution(t.Context(), id)
			if err != nil || state.State != "canceled" {
				t.Fatalf("%v not terminal: %+v %v", id, state, err)
			}
		}
		if calls.Load() != 2 {
			t.Fatalf("capacity not reused; handler entries=%d", calls.Load())
		}
	})
}

func TestEmptyAndNonUTF8ToolErrors(t *testing.T) {
	for _, message := range []string{"", strings.Repeat("日", 2000), "invalid\xfftext"} {
		t.Run(fmt.Sprint(len(message)), func(t *testing.T) {
			worker := echoTool(func(_ tool.Context, _ json.RawMessage) (json.RawMessage, error) {
				return tool.Text("partial"), errors.New(message)
			})
			endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
			c := dial(t, endpoint, p.client, []tool.Tool{worker})
			data, err := invoke(t, c, `{"text":"input"}`)
			var toolErr *ToolError
			if !errors.As(err, &toolErr) || string(data) != `{"text":"partial"}` || !utf8.ValidString(toolErr.Message) || len(toolErr.Message) > 4096 {
				t.Fatalf("partial=%v err=%v", data, err)
			}
		})
	}
}

type contentFixture struct {
	parts   []model.ContentPart
	partial bool
}

func (contentFixture) Definition() tool.Definition {
	return tool.Definition{Name: "content", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}

func (t contentFixture) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	var err error
	if t.partial {
		err = errors.New("partial remote error")
	}
	return tool.Result{Data: json.RawMessage(`{"value":7}`), Content: t.parts}, err
}

func TestWorkerPreservesContentAndPartialData(t *testing.T) {
	for _, name := range []string{"absent", "empty", "partial"} {
		t.Run(name, func(t *testing.T) {
			source := contentFixture{}
			switch name {
			case "empty":
				source.parts = []model.ContentPart{}
			case "partial":
				source.parts = []model.ContentPart{{Text: "first"}, {Text: "second"}}
				source.partial = true
			}
			endpoint, pki := fixture(t, []tool.Tool{source}, Limits{})
			client := dial(t, endpoint, pki.client, []tool.Tool{source})
			registry, err := tool.NewRegistry(client.Tools())
			if err != nil {
				t.Fatal(err)
			}
			result, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "content", Arguments: json.RawMessage(`{}`)}))
			if (err != nil) != source.partial || string(result.Data) != `{"value":7}` || (result.Content == nil) != (source.parts == nil) || len(result.Content) != len(source.parts) {
				t.Fatalf("wire result lost: %+v %v", result, err)
			}
			for i, part := range source.parts {
				if result.Content[i] != part {
					t.Fatal("content order changed")
				}
			}
		})
	}
}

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
	p := certificates(t)
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { return b, nil })
	server := func(limit int) error {
		_, err := NewServer(ServerConfig{TLS: p.server, AllowedClients: []string{"spiffe://zenloop.test/app"}, Workspace: t.TempDir(), Tools: []tool.Tool{worker}, Limits: Limits{MaxPayloadBytes: limit}})
		return err
	}
	if err := server(0); err != nil {
		t.Fatalf("default limit rejected: %v", err)
	}
	for _, n := range []int{-1, int(^uint(0) >> 1)} {
		if _, err := Dial(t.Context(), ClientConfig{MaxPayloadBytes: n}); err == nil || !strings.Contains(err.Error(), "payload limit") {
			t.Fatalf("client accepted invalid limit %d: %v", n, err)
		}
		if err := server(n); err == nil {
			t.Fatalf("server accepted invalid limit %d", n)
		}
	}
}
