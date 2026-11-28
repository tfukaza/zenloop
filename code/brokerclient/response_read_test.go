package brokerclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	wire "github.com/tfukaza/zenloop/internal/brokerwire"
)

type observedBody struct {
	io.Reader
	closed bool
}

func (b *observedBody) Close() error { b.closed = true; return nil }

func TestRemoteResponseBoundsAndCompletion(t *testing.T) {
	valid, err := json.Marshal(wire.Response{Protocol: wire.ProtocolVersion, Messages: []wire.Message{{ID: "message", Body: []byte{0, 255, 128, 10}}}})
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("body read failed")
	for _, tc := range []struct {
		name      string
		data      []byte
		limit     int64
		length    int64
		readError error
		valid     bool
	}{
		{"exact unknown length", valid, int64(len(valid)), -1, nil, true},
		{"wrong content length", valid, int64(len(valid)), 1, nil, true},
		{"over limit", valid, int64(len(valid) - 1), -1, nil, false},
		{"trailing whitespace", append(bytes.Clone(valid), '\n', ' '), int64(len(valid) + 2), -1, nil, true},
		{"whitespace over limit", append(bytes.Clone(valid), '\n', ' '), int64(len(valid) + 1), -1, nil, false},
		{"second value", append(bytes.Clone(valid), []byte(" {}")...), int64(len(valid) + 3), -1, nil, false},
		{"trailing junk", append(bytes.Clone(valid), '!'), int64(len(valid) + 1), -1, nil, false},
		{"truncated", valid[:len(valid)-1], int64(len(valid)), -1, nil, false},
		{"read error after JSON", valid, int64(len(valid) + 1), -1, failure, false},
		{"protocol mismatch", []byte(`{"Protocol":99}`), 1024, -1, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reader io.Reader = bytes.NewReader(tc.data)
			if tc.readError != nil {
				reader = io.MultiReader(reader, failingReader{tc.readError})
			}
			body := &observedBody{Reader: iotest.OneByteReader(reader)}
			c := &Client{frame: tc.limit, http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_ = r.Body.Close()
				return &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: tc.length, Body: body}, nil
			})}}
			got, err := c.post(t.Context(), wire.OperationPath, wire.Request{})
			if (err == nil) != tc.valid || !body.closed {
				t.Fatalf("response err=%v closed=%t", err, body.closed)
			}
			if tc.readError != nil && !errors.Is(err, tc.readError) {
				t.Fatalf("lost read error: %v", err)
			}
			if tc.valid && (len(got.Messages) != 1 || !bytes.Equal(got.Messages[0].Body, []byte{0, 255, 128, 10})) {
				t.Fatalf("response bytes changed: %+v", got)
			}
		})
	}
}

func TestRemoteResponseFinalBytesWithReadError(t *testing.T) {
	failure := errors.New("final read failed")
	body := &observedBody{Reader: &finalErrorReader{data: []byte(`{"Protocol":1} `), err: failure}}
	c := &Client{frame: 1024, http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		_ = r.Body.Close()
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: body}, nil
	})}}
	if _, err := c.post(t.Context(), wire.OperationPath, wire.Request{}); !errors.Is(err, failure) || !body.closed {
		t.Fatalf("final read error=%v closed=%t", err, body.closed)
	}
}

type finalErrorReader struct {
	data []byte
	err  error
}

func (r *finalErrorReader) Read(p []byte) (int, error) {
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, r.err
	}
	return n, nil
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func BenchmarkRemoteResponseRead(b *testing.B) {
	for _, count := range []int{0, 1, 32} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			want := wire.Response{Protocol: wire.ProtocolVersion, Messages: make([]wire.Message, count)}
			for i := range want.Messages {
				want.Messages[i] = wire.Message{ID: "message", From: []byte("sender"), Queue: "inbox", Body: []byte(strings.Repeat("x", 16<<10))}
			}
			if count == 0 {
				want.Messages = nil
			}
			data, err := json.Marshal(want)
			if err != nil {
				b.Fatal(err)
			}
			c := &Client{frame: 64 << 20, http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_ = r.Body.Close()
				return &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: -1, Body: io.NopCloser(bytes.NewReader(data))}, nil
			})}}
			got, err := c.post(b.Context(), wire.OperationPath, wire.Request{})
			if err != nil || !reflect.DeepEqual(got, want) {
				b.Fatalf("response mismatch err=%v", err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				if _, err := c.post(b.Context(), wire.OperationPath, wire.Request{}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
