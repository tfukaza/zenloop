package providerutil

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
)

func TestEncodeImmutableJSONAndFallback(t *testing.T) {
	raw := model.NewJSON([]byte(`{"integer":9007199254740993,"decimal":1.2300e+09,"signature":"opaque<&>","future":{"n":3}}`))
	fields := map[string]any{"input": []any{raw, model.JSON{}, "<tag>&\n\t\x00中文", map[string]any{"key\n\"": true}}, "fallback": struct {
		Text string `json:"text"`
	}{"<tag>&"}, "model": "original"}
	options := map[string]json.RawMessage{"model": json.RawMessage(`"override"`)}
	encoded, err := encodeBytes(fields, options)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"model": "override", "input": []any{map[string]any{"integer": json.Number("9007199254740993"), "decimal": json.Number("1.2300e+09"), "signature": "opaque<&>", "future": map[string]any{"n": json.Number("3")}}, nil, "<tag>&\n\t\x00中文", map[string]any{"key\n\"": true}}, "fallback": map[string]any{"text": "<tag>&"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("encoded request: %s", encoded)
	}
	if bytes.Contains(encoded, []byte(`\u003c`)) || !bytes.Contains(encoded, []byte("1.2300e+09")) {
		t.Fatalf("escaping or lexical numbers changed: %s", encoded)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("extra JSON: %v", err)
	}
}

func TestEncodeInvalidImmutableJSONStopsHTTP(t *testing.T) {
	t.Setenv("ZENLOOP_ENCODE_TEST_KEY", "test-key")
	for _, raw := range [][]byte{{}, []byte(" "), []byte("{} {}"), []byte(`{"bad":`)} {
		for _, value := range []any{model.NewJSON(raw), []any{model.NewJSON(raw)}, struct{ Raw model.JSON }{model.NewJSON(raw)}} {
			calls := 0
			h := HTTP{Provider: "openai", BaseURL: "https://provider.invalid", Connection: provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_ENCODE_TEST_KEY"}}, Client: &http.Client{Transport: encodeTransport(func(*http.Request) (*http.Response, error) {
				calls++
				t.Error("invalid request reached transport")
				return nil, io.ErrUnexpectedEOF
			})}}
			if _, err := h.Post(t.Context(), "generate", map[string]any{"input": value}, nil); err == nil || calls != 0 {
				t.Fatalf("invalid JSON accepted: %q calls=%d err=%v", raw, calls, err)
			}
		}
	}
}

type encodeTransport func(*http.Request) (*http.Response, error)

func (f encodeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEncodeImmutableScalars(t *testing.T) {
	for _, raw := range []string{`"text<&>"`, `9007199254740993`, `1.2300e+09`, `true`, `false`, `null`} {
		encoded, err := encodeBytes(map[string]any{"value": model.NewJSON([]byte(raw))}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &got); err != nil || string(got["value"]) != raw {
			t.Fatalf("scalar changed: %s err=%v", encoded, err)
		}
	}
}

func TestEncodeCyclesRetainStandardRejection(t *testing.T) {
	cycle := map[string]any{}
	cycle["self"] = cycle
	cycle["native"] = model.NewJSON([]byte(`{}`))
	if _, err := Encode(cycle, nil); err == nil {
		t.Fatal("cyclic map accepted")
	}
	list := make([]any, 1)
	list[0] = list
	if _, err := Encode(map[string]any{"input": list}, nil); err == nil {
		t.Fatal("cyclic list accepted")
	}
}

func TestEncodeRawUnicodeMatchesStandardEncoder(t *testing.T) {
	for _, input := range [][]byte{{'"', 255, '"'}, []byte(`"\ud800"`), []byte(`"\udc00"`), []byte(`"\ud83d\ude00"`)} {
		raw := model.NewJSON(input)
		for _, value := range []any{raw, struct{ Raw model.JSON }{raw}} {
			fields := map[string]any{"value": value}
			got, err := encodeBytes(fields, nil)
			if err != nil {
				t.Fatal(err)
			}
			var expected bytes.Buffer
			encoder := json.NewEncoder(&expected)
			encoder.SetEscapeHTML(false)
			if err := encoder.Encode(fields); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, expected.Bytes()) {
				t.Fatalf("raw encoding differs: got %q want %q", got, expected.Bytes())
			}
		}
	}
}

func BenchmarkEncodeImmutableHistory(b *testing.B) {
	for _, size := range []int{256, 64 << 10, 1 << 20} {
		raw := model.NewJSON([]byte(`{"type":"reasoning","signature":"` + strings.Repeat("s", size) + `","future":9007199254740993}`))
		fields := map[string]any{"model": "fake", "input": []any{raw, struct{ Role, Content string }{"user", "continue"}}, "stream": false}
		for _, implementation := range []string{"standard", "direct"} {
			b.Run(fmt.Sprintf("%s/%d", implementation, size), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if implementation == "direct" {
						if _, err := Encode(fields, nil); err != nil {
							b.Fatal(err)
						}
					} else {
						var body bytes.Buffer
						encoder := json.NewEncoder(&body)
						encoder.SetEscapeHTML(false)
						if err := encoder.Encode(fields); err != nil {
							b.Fatal(err)
						}
					}
				}
			})
		}
	}
}

func BenchmarkEncodeCommonRequests(b *testing.B) {
	input := make([]any, 50)
	for i := range input {
		input[i] = struct{ Type, CallID, Output string }{"function_call_output", fmt.Sprint(i), strings.Repeat("x", 4096)}
	}
	for _, tc := range []struct {
		name   string
		fields map[string]any
	}{
		{"short", map[string]any{"model": "fake", "input": []any{struct{ Role, Content string }{"user", "question"}}, "instructions": "system", "stream": false}},
		{"tools50", map[string]any{"model": "fake", "input": input, "instructions": "system", "stream": false}},
	} {
		for _, implementation := range []string{"standard", "direct"} {
			b.Run(tc.name+"/"+implementation, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if implementation == "direct" {
						if _, err := Encode(tc.fields, nil); err != nil {
							b.Fatal(err)
						}
					} else {
						var body bytes.Buffer
						encoder := json.NewEncoder(&body)
						encoder.SetEscapeHTML(false)
						if err := encoder.Encode(tc.fields); err != nil {
							b.Fatal(err)
						}
					}
				}
			})
		}
	}
}

func encodeBytes(fields map[string]any, options map[string]json.RawMessage) ([]byte, error) {
	body, err := Encode(fields, options)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(body.Reader())
}
