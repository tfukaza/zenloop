package wire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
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
			h := HTTP{Provider: "openai", BaseURL: "https://provider.invalid", Connection: provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_ENCODE_TEST_KEY"}}, Client: &http.Client{Transport: providertest.RoundTripper(func(*http.Request) (*http.Response, error) {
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

func TestBodySharesPreparedAndNativeStorage(t *testing.T) {
	text := model.NewPreparedText("left\n日本語 right")
	native := model.NewJSON([]byte(` { "n":1.2300e+09,"unknown":"signature" } `))
	body, err := Encode(map[string]any{"text": text, "native": native}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var prepared []string
	for part := range text.JSONParts() {
		prepared = append(prepared, part)
	}
	for _, wanted := range append(prepared, native.String()) {
		if len(wanted) < 5 {
			continue
		}
		found := false
		for _, part := range body.parts {
			if len(part) > 0 && unsafe.StringData(part) == unsafe.StringData(wanted) {
				found = true
			}
		}
		if !found {
			t.Fatalf("body did not share %q", wanted)
		}
	}
	data, err := io.ReadAll(body.Reader())
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) != body.Len() || !bytes.Contains(data, []byte(native.String())) {
		t.Fatalf("length/native mismatch %s", data)
	}
	var value struct{ Text string }
	if err := json.Unmarshal(data, &value); err != nil || value.Text != text.String() {
		t.Fatalf("text: %+v %v", value, err)
	}
	reader := body.Reader()
	var tiny []byte
	for {
		var one [1]byte
		n, err := reader.Read(one[:])
		tiny = append(tiny, one[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(tiny, data) {
		t.Fatal("small reads differ")
	}
	for range 2 {
		if n, err := reader.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Fatalf("EOF: %d %v", n, err)
		}
	}
}

func TestBodyOptionsAreMergedBeforeValidation(t *testing.T) {
	invalid := model.NewJSON([]byte("{"))
	if _, err := Encode(map[string]any{"input": invalid}, map[string]json.RawMessage{"input": json.RawMessage(`[]`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := Encode(map[string]any{"input": model.NewPreparedText("valid")}, map[string]json.RawMessage{"input": json.RawMessage(`{`)}); err == nil {
		t.Fatal("invalid override accepted")
	}
	if _, err := Encode(map[string]any{"unsupported": func() {}}, nil); err == nil {
		t.Fatal("function accepted")
	}
}

func TestHTTPOptionsValidateFinalBody(t *testing.T) {
	t.Setenv("ZENLOOP_BODY_TEST_KEY", "test")
	calls := 0
	client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		defer r.Body.Close()
		data, err := io.ReadAll(r.Body)
		if err != nil || string(data) != "{\"input\":[]}\n" {
			t.Fatalf("final body %q: %v", data, err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
	})}
	h := HTTP{Provider: "test", BaseURL: "https://test.invalid", Client: client, Connection: provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_BODY_TEST_KEY"}}}
	if _, err := h.Post(t.Context(), "generate", map[string]any{"input": model.NewJSON([]byte("{"))}, map[string]json.RawMessage{"input": json.RawMessage(`[]`)}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("valid replacement made %d calls", calls)
	}
	if _, err := h.Post(t.Context(), "generate", map[string]any{"input": model.NewPreparedText("valid")}, map[string]json.RawMessage{"input": json.RawMessage(`{`)}); err == nil {
		t.Fatal("invalid replacement accepted")
	}
	if calls != 1 {
		t.Fatal("invalid replacement reached transport")
	}
}

func TestHTTPSharedBodyReplayAndConcurrency(t *testing.T) {
	t.Setenv("ZENLOOP_BODY_TEST_KEY", "test")
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var starts, finishes atomic.Int64
			wanted := model.NewPreparedText(strings.Repeat("code\n\"日本語", 100))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				if r.ContentLength != int64(len(data)) {
					t.Errorf("length %d vs %d", r.ContentLength, len(data))
				}
				var body struct{ Text string }
				if err := json.Unmarshal(data, &body); err != nil || body.Text != wanted.String() {
					t.Errorf("body %q %v", data, err)
				}
				if r.URL.Path == "/start" {
					starts.Add(1)
					http.Redirect(w, r, "/end", status)
					return
				}
				finishes.Add(1)
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{}`)
			}))
			defer server.Close()
			h := HTTP{Provider: "test", BaseURL: server.URL, Client: server.Client(), Connection: provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_BODY_TEST_KEY"}}}
			// Replaying after a partial original read must begin at the first byte.
			body, err := Encode(map[string]any{"text": wanted}, nil)
			if err != nil {
				t.Fatal(err)
			}
			first := body.Reader()
			if _, err := first.Read(make([]byte, 3)); err != nil {
				t.Fatal(err)
			}
			independent, err := io.ReadAll(body.Reader())
			if err != nil || int64(len(independent)) != body.Len() {
				t.Fatal("reader state shared")
			}
			var wg sync.WaitGroup
			for range 3 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if _, err := h.Post(t.Context(), "start", map[string]any{"text": wanted}, nil); err != nil {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			if starts.Load() != 3 || finishes.Load() != 3 {
				t.Fatalf("requests %d/%d", starts.Load(), finishes.Load())
			}
		})
	}
}

func TestHTTPBodyGetBodyAndActiveCancellation(t *testing.T) {
	t.Setenv("ZENLOOP_BODY_TEST_KEY", "test")
	text := model.NewPreparedText("unchanged\n日本語")
	expected, err := encodeBytes(map[string]any{"text": text}, nil)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if _, err := io.ReadFull(r.Body, make([]byte, 3)); err != nil {
			return nil, err
		}
		if r.GetBody == nil {
			return nil, fmt.Errorf("missing GetBody")
		}
		replay, err := r.GetBody()
		if err != nil {
			return nil, err
		}
		defer replay.Close()
		data, err := io.ReadAll(replay)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(data, expected) || r.ContentLength != int64(len(expected)) {
			return nil, fmt.Errorf("replay/length changed")
		}
		close(entered)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	h := HTTP{Provider: "test", BaseURL: "https://test.invalid", Client: client, Connection: provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_BODY_TEST_KEY"}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := h.Post(ctx, "generate", map[string]any{"text": text}, nil); done <- err }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("transport did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request did not exit")
	}
	after, err := encodeBytes(map[string]any{"text": text}, nil)
	if err != nil || !bytes.Equal(after, expected) {
		t.Fatal("canceled request changed text")
	}
}

func TestBodyConcurrentReadAndClose(t *testing.T) {
	body, err := Encode(map[string]any{"text": model.NewPreparedText(strings.Repeat("x", 1<<16))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := body.Reader()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 1000 {
			_ = r.Close()
		}
	}()
	data, err := io.ReadAll(r)
	wg.Wait()
	if err != nil || int64(len(data)) != body.Len() {
		t.Fatalf("read/close %d %v", len(data), err)
	}
}
