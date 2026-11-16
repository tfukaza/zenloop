package providerutil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
)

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
	client := &http.Client{Transport: encodeTransport(func(r *http.Request) (*http.Response, error) {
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
	client := &http.Client{Transport: encodeTransport(func(r *http.Request) (*http.Response, error) {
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

func TestHistoryProjectionAndResetKeepPreparedStorage(t *testing.T) {
	history := []model.Message{
		model.NewMessage(model.MessageInput{Role: model.User, Text: "user\n日本語"}),
		model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "assistant\n日本語", Replay: model.NewReplay("foreign", "model", "endpoint", nil), ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "public", ProviderID: "native", Name: "read", Arguments: json.RawMessage(`{}`)})}}),
		model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "public", ProviderID: "native", Name: "read", Data: json.RawMessage(`{"text":"payload\n日本語"}`)})}}),
	}
	projected, err := PortableHistory(model.NewList(history), func(model.Replay) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	reset, err := ResetHistory(t.Context(), projected)
	if err != nil {
		t.Fatal(err)
	}
	parts := func(text model.PreparedText) []string {
		var out []string
		for part := range text.JSONParts() {
			out = append(out, part)
		}
		return out
	}
	check := func(before, after model.PreparedText) {
		t.Helper()
		left, right := parts(before), parts(after)
		if len(left) != len(right) {
			t.Fatal("prepared storage shape changed")
		}
		for i := range left {
			if left[i] != right[i] || unsafe.StringData(left[i]) != unsafe.StringData(right[i]) {
				t.Fatal("history payload was copied")
			}
		}
	}
	for _, out := range [][]model.Message{projected, reset} {
		check(history[0].PreparedText(), out[0].PreparedText())
		check(history[1].PreparedText(), out[1].PreparedText())
		check(history[2].ToolResults().At(0).PreparedEnvelope(), out[2].ToolResults().At(0).PreparedEnvelope())
	}
}
