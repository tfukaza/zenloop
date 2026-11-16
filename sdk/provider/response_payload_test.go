package provider_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

var responseVendors = []string{"openai", "anthropic", "google", "inception"}

type payloadResponse struct {
	body, key, value, text string
	blocks                 []string
}

func responsePayload(vendor, mode string, size int) payloadResponse {
	text := "done"
	payload := strings.Repeat("x", size)
	if mode == "visible" {
		text = strings.Repeat("source\n\t\"日本語\\", size/len("source\n\t\"日本語\\"))
	}
	count := 1
	if mode == "many" {
		count = 128
		payload = strings.Repeat("x", size/count)
	}
	if mode == "ignored" || mode == "visible" {
		payload = ""
	}
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	blocks := make([]string, 0, count+1)
	key, suffix := "output", `,"status":"completed","usage":{"input_tokens":17,"output_tokens":3}}`
	var block string
	switch vendor {
	case "openai":
		block = `{ "type":"reasoning", "summary":[], "encrypted_content":` + quote(payload) + `, "future":1.2300e+09 }`
		for i := range count {
			blocks = append(blocks, strings.TrimSuffix(block, " }")+fmt.Sprintf(`, "index":%d }`, i))
		}
		blocks = append(blocks, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":`+quote(text)+`}]}`)
	case "anthropic":
		key, suffix = "content", `,"stop_reason":"end_turn","usage":{"input_tokens":17,"output_tokens":3}}`
		block = `{ "type":"redacted_thinking", "data":` + quote(payload) + `, "future":1.2300e+09 }`
		for i := range count {
			blocks = append(blocks, strings.TrimSuffix(block, " }")+fmt.Sprintf(`, "index":%d }`, i))
		}
		blocks = append(blocks, `{"type":"text","text":`+quote(text)+`}`)
	case "google":
		key, suffix = "steps", `,"status":"completed","usage":{"total_input_tokens":17,"total_output_tokens":3}}`
		block = `{ "type":"thought", "summary":[], "signature":` + quote(payload) + `, "future":1.2300e+09 }`
		for i := range count {
			blocks = append(blocks, strings.TrimSuffix(block, " }")+fmt.Sprintf(`, "index":%d }`, i))
		}
		blocks = append(blocks, `{"type":"model_output","content":[{"type":"text","text":`+quote(text)+`}]}`)
	case "inception":
		key, suffix = "choices", `,"usage":{"prompt_tokens":17,"completion_tokens":3}}`
		chunks := make([]string, count)
		for i := range chunks {
			chunks[i] = quote(fmt.Sprintf("%d:", i) + payload)
		}
		blocks = append(blocks, `{ "role":"assistant", "content":`+quote(text)+`, "future":[`+strings.Join(chunks, ",")+`], "number":1.2300e+09 }`)
	}
	value := "[" + strings.Join(blocks, ",") + "]"
	if vendor == "inception" {
		value = `[{"index":0,"message":` + blocks[0] + `,"finish_reason":"stop"}]`
	}
	body := `{"id":"response","model":"reported","` + key + `":` + value + suffix
	if mode == "ignored" {
		body = body[:len(body)-1] + `,"ignored":` + quote(strings.Repeat("x", size)) + `}`
	}
	return payloadResponse{body: body, key: key, value: value, text: text, blocks: blocks}
}

func payloadModel(tb testing.TB, vendor string, transport sharedTransport) model.Model {
	tb.Helper()
	connection := provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_RESPONSE_PAYLOAD_KEY"}}
	client := &http.Client{Transport: transport}
	var m model.Model
	var err error
	switch vendor {
	case "openai":
		m, err = bindOpenAIModel(openai.ClientConfig{BaseURL: "https://response.invalid", Connection: connection, HTTPClient: client}, openai.ModelConfig{Model: "fake"})
	case "anthropic":
		m, err = bindAnthropicModel(anthropic.ClientConfig{BaseURL: "https://response.invalid", Connection: connection, HTTPClient: client}, anthropic.ModelConfig{Model: "fake"})
	case "google":
		m, err = bindGoogleModel(google.ClientConfig{BaseURL: "https://response.invalid", Connection: connection, HTTPClient: client}, google.ModelConfig{Model: "fake"})
	case "inception":
		m, err = bindInceptionModel(inception.ClientConfig{BaseURL: "https://response.invalid", Connection: connection, HTTPClient: client}, inception.ModelConfig{Model: "fake"})
	}
	if err != nil {
		tb.Fatal(err)
	}
	return m
}

func payloadReply(r *http.Request, body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func TestResponseEnvelopeSemantics(t *testing.T) {
	t.Setenv("ZENLOOP_RESPONSE_PAYLOAD_KEY", "test")
	for _, vendor := range responseVendors {
		t.Run(vendor, func(t *testing.T) {
			f := responsePayload(vendor, "opaque", 32)
			for _, tc := range []struct {
				name, body string
				fail       bool
				blocks     int
			}{
				{"exact-case", f.body[:len(f.body)-1] + `,"` + strings.ToUpper(f.key) + `":null,"ID":"wrong"}`, false, len(f.blocks)},
				{"replaced-invalid-array", `{"` + f.key + `":false,` + f.body[1:], false, len(f.blocks)},
				{"replaced-array", `{"` + f.key + `":[{"bad":true}],` + f.body[1:], false, len(f.blocks)},
				{"final-null", f.body[:len(f.body)-1] + `,"` + f.key + `":null}`, vendor == "inception", 0},
				{"final-invalid", f.body[:len(f.body)-1] + `,"` + f.key + `":false}`, true, 0},
				{"replaced-metadata", f.body[:len(f.body)-1] + `,"usage":{"output_tokens":3,"completion_tokens":3,"total_output_tokens":3},"reasoning":{"context":"old"},"reasoning":{}}`, false, len(f.blocks)},
				{"optional-malformed", f.body[:len(f.body)-1] + `,"id":false,"model":{},"service_tier":[],"usage":true}`, false, len(f.blocks)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					m := payloadModel(t, vendor, func(r *http.Request) (*http.Response, error) {
						defer r.Body.Close()
						_, err := io.Copy(io.Discard, r.Body)
						return payloadReply(r, tc.body), err
					})
					out, err := m.Generate(t.Context(), model.Request{})
					if (err != nil) != tc.fail {
						t.Fatalf("failure=%v: %v", tc.fail, err)
					}
					if !tc.fail && out.Message.Replay().Blocks().Len() != tc.blocks {
						t.Fatalf("replay count=%d want %d", out.Message.Replay().Blocks().Len(), tc.blocks)
					}
					if tc.name == "replaced-metadata" && (out.InputTokenCount != nil || out.Metadata.ReasoningContext != "") {
						t.Fatalf("metadata merged instead of replaced: %+v", out)
					}
					if tc.name == "optional-malformed" && (out.Metadata.ResponseID != "" || out.Metadata.Model != "" || out.Metadata.ServiceTier != "" || out.InputTokenCount != nil || out.Usage.InputTokens != 0 || out.Usage.OutputTokens != 0) {
						t.Fatalf("malformed metadata was retained: %+v", out)
					}
					if tc.name == "exact-case" && out.Metadata.ResponseID != "response" {
						t.Fatalf("case changed metadata: %+v", out.Metadata)
					}
				})
			}
		})
	}
}

func TestResponsePayloadReplay(t *testing.T) {
	t.Setenv("ZENLOOP_RESPONSE_PAYLOAD_KEY", "test")
	for _, vendor := range responseVendors {
		t.Run(vendor, func(t *testing.T) {
			f := responsePayload(vendor, "many", 4096)
			calls := 0
			m := payloadModel(t, vendor, func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				calls++
				if calls == 2 {
					remaining := raw
					for _, block := range f.blocks {
						offset := bytes.Index(remaining, []byte(block))
						if offset < 0 {
							return nil, fmt.Errorf("native lexical bytes changed")
						}
						remaining = remaining[offset+len(block):]
					}
				}
				if calls > 2 {
					return nil, fmt.Errorf("unexpected call")
				}
				return payloadReply(r, f.body), nil
			})
			out, err := m.Generate(t.Context(), model.Request{})
			if err != nil {
				t.Fatal(err)
			}
			if out.Message.Text() != f.text || out.InputTokenCount == nil || out.InputTokenCount.Tokens != 17 {
				t.Fatalf("projection/count mismatch: %+v", out)
			}
			if out.Message.Replay().Blocks().Len() != len(f.blocks) {
				t.Fatal("native block count changed")
			}
			for i, block := range out.Message.Replay().Blocks().All() {
				if block.String() != f.blocks[i] {
					t.Fatalf("native block %d changed", i)
				}
			}
			if _, err = m.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{out.Message}})); err != nil {
				t.Fatal(err)
			}
			if calls != 2 {
				t.Fatalf("calls=%d", calls)
			}
		})
	}
}

var responsePayloadSink model.Response

func BenchmarkResponsePayload(b *testing.B) {
	b.Setenv("ZENLOOP_RESPONSE_PAYLOAD_KEY", "test")
	for _, vendor := range responseVendors {
		for _, mode := range []string{"opaque", "visible", "many", "ignored"} {
			for _, mib := range []int{0, 1, 8} {
				if mib == 0 && mode != "opaque" {
					continue
				}
				b.Run(fmt.Sprintf("%s/%s/MiB=%d", vendor, mode, mib), func(b *testing.B) {
					f := responsePayload(vendor, mode, mib<<20)
					m := payloadModel(b, vendor, func(r *http.Request) (*http.Response, error) {
						defer r.Body.Close()
						_, err := io.Copy(io.Discard, r.Body)
						return payloadReply(r, f.body), err
					})
					req := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "inspect"})}})
					out, err := m.Generate(b.Context(), req)
					if err != nil || out.Message.Text() != f.text || out.StopReason != model.Complete {
						b.Fatalf("fixture: %v", err)
					}
					b.ReportAllocs()
					b.SetBytes(int64(len(f.body)))
					for b.Loop() {
						responsePayloadSink, err = m.Generate(b.Context(), req)
						if err != nil {
							b.Fatal(err)
						}
					}
					responsePayloadSink = model.Response{}
				})
			}
		}
	}
}

// TestResponseRetainedMemory runs in a fresh process for each selected case. The
// model, transport and source are gone before the returned response is measured.
func TestResponseRetainedMemory(t *testing.T) {
	selected := os.Getenv("ZENLOOP_RESPONSE_MEMORY")
	if selected == "" {
		t.Skip("set vendor/mode/MiB")
	}
	parts := strings.Split(selected, "/")
	if len(parts) != 3 {
		t.Fatal("expected vendor/mode/MiB")
	}
	mib, err := strconv.Atoi(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZENLOOP_RESPONSE_PAYLOAD_KEY", "test")
	generate := func(size int) model.Response {
		f := responsePayload(parts[0], parts[1], size)
		m := payloadModel(t, parts[0], func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			_, err := io.Copy(io.Discard, r.Body)
			return payloadReply(r, f.body), err
		})
		out, err := m.Generate(context.Background(), model.Request{})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	_ = generate(0)
	runtime.GC()
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	out := generate(mib << 20)
	runtime.GC()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	t.Logf("%s retained delta=%d bytes", selected, int64(after.HeapAlloc)-int64(before.HeapAlloc))
	if out.StopReason != model.Complete {
		t.Fatal("unexpected response")
	}
	runtime.KeepAlive(out)
}

func TestMalformedResponseProjectionRetainsCompleteReplay(t *testing.T) {
	t.Setenv("ZENLOOP_RESPONSE_PAYLOAD_KEY", "test")
	for _, vendor := range responseVendors {
		t.Run(vendor, func(t *testing.T) {
			f := responsePayload(vendor, "many", 1024)
			invalid := 2
			if vendor == "inception" {
				invalid = 0
			}
			replacement := `{"type":false}`
			if vendor == "inception" {
				replacement = `{"role":false}`
			}
			f.body = strings.Replace(f.body, f.blocks[invalid], replacement, 1)
			f.blocks[invalid] = replacement
			m := payloadModel(t, vendor, func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				_, err := io.Copy(io.Discard, r.Body)
				return payloadReply(r, f.body), err
			})
			out, err := m.Generate(t.Context(), model.Request{})
			if err == nil {
				t.Fatal("invalid typed projection accepted")
			}
			if out.Message.Replay().Blocks().Len() != len(f.blocks) {
				t.Fatalf("replay lost after projection failure: %d", out.Message.Replay().Blocks().Len())
			}
			for i, block := range out.Message.Replay().Blocks().All() {
				if block.String() != f.blocks[i] {
					t.Fatalf("block %d changed after projection failure", i)
				}
			}
		})
	}
}

func TestInceptionDuplicateMessageReplacesProjection(t *testing.T) {
	t.Setenv("ZENLOOP_RESPONSE_PAYLOAD_KEY", "test")
	const latest = `{"content":"done"}`
	body := `{"choices":[{"index":0,"message":{"role":"assistant","content":"stale"},"message":` + latest + `,"finish_reason":"stop"}]}`
	m := payloadModel(t, "inception", func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		_, err := io.Copy(io.Discard, r.Body)
		return payloadReply(r, body), err
	})
	out, err := m.Generate(t.Context(), model.Request{})
	if err == nil {
		t.Fatal("earlier message role incorrectly merged")
	}
	if out.Message.Replay().Blocks().Len() != 1 || out.Message.Replay().Blocks().At(0).String() != latest {
		t.Fatal("latest message replay not retained")
	}
}
