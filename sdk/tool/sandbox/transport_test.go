package sandbox

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

type exchangeResult struct {
	data json.RawMessage
	err  error
}

func exchangeFixture(t *testing.T, e *Executor) (*wire.Writer, io.Reader, <-chan exchangeResult) {
	t.Helper()
	return exchangeFixtureWithIDs(t, e, nil)
}

func exchangeFixtureWithIDs(t *testing.T, e *Executor, ids wordid.Allocator) (*wire.Writer, io.Reader, <-chan exchangeResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	incoming, send := io.Pipe()
	receive, outgoing := io.Pipe()
	done := make(chan exchangeResult, 1)
	go func() {
		data, err := e.exchange(ctx, tool.Context{Context: ctx, CallID: "outer-calm-blue-otter-1", IDs: ids}, incoming, &wire.Writer{W: outgoing})
		_ = outgoing.Close()
		done <- exchangeResult{data.Data, err}
	}()
	t.Cleanup(func() { cancel(); _ = incoming.Close(); _ = send.Close(); _ = outgoing.Close(); _ = receive.Close() })
	return &wire.Writer{W: send}, receive, done
}
func receiveResult(t *testing.T, done <-chan exchangeResult) exchangeResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(10 * time.Second):
		t.Fatal("exchange did not finish")
		return exchangeResult{}
	}
}

func TestTransportRejectsMalformedAndReplayedCalls(t *testing.T) {
	for _, test := range []struct {
		name   string
		frames []wire.Frame
	}{
		{"unknown message", []wire.Frame{{Type: "unexpected"}}},
		{"zero ID", []wire.Frame{{Type: "call", Name: "unknown", Arguments: json.RawMessage(`{}`)}}},
		{"replay ID", []wire.Frame{{Type: "call", ID: 1, Name: "unknown", Arguments: json.RawMessage(`{}`)}, {Type: "call", ID: 1, Name: "unknown", Arguments: json.RawMessage(`{}`)}}},
		{"oversized arguments", []wire.Frame{{Type: "call", ID: 1, Name: "unknown", Arguments: json.RawMessage(`{"text":"` + strings.Repeat("x", wire.MaxPayload) + `"}`)}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			e, err := New(Config{Backend: runnerBackend{t}})
			if err != nil {
				t.Fatal(err)
			}
			writer, reader, done := exchangeFixture(t, e)
			drained := make(chan struct{})
			go func() { _, _ = io.Copy(io.Discard, reader); close(drained) }()
			for _, frame := range test.frames {
				_ = writer.Write(frame)
			}
			result := receiveResult(t, done)
			if result.err == nil || result.data != nil {
				t.Fatalf("malformed request passed: %v %v", result.data, result.err)
			}
			<-drained
		})
	}
}

func TestTransportBoundsQueueAndRevokesCallsOnExit(t *testing.T) {
	var active, calls atomic.Int32
	entered := make(chan struct{})
	hold, err := tooltest.New("hold", "hold", func(c tool.Context, _ struct{}) (tool.TextResult, error) {
		if calls.Add(1) > 1 {
			return tool.TextResult{Text: "recovered"}, nil
		}
		active.Add(1)
		defer active.Add(-1)
		close(entered)
		<-c.Done()
		return tool.TextResult{}, c.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{hold}, MaxConcurrentToolCalls: 1})
	if err != nil {
		t.Fatal(err)
	}
	writer, reader, done := exchangeFixture(t, e)
	if err := writer.Write(wire.Frame{Type: "call", ID: 1, Name: "hold", Arguments: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("tool did not enter")
	}
	for id := uint64(2); id <= 5; id++ {
		if err := writer.Write(wire.Frame{Type: "call", ID: id, Name: "hold", Arguments: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	response, err := wire.Read(reader)
	if err != nil || response.ID != 5 || response.Error == nil || !strings.Contains(response.Error.Message, "capacity") {
		t.Fatalf("queue was not bounded: %+v %v", response, err)
	}
	if active.Load() != 1 {
		t.Fatalf("extra tools ran: %d", active.Load())
	}
	if err := writer.Write(wire.Frame{Type: "exit", Output: &builtin.ShellOutput{ExitCode: 0}}); err != nil {
		t.Fatal(err)
	}
	result := receiveResult(t, done)
	if result.err != nil || active.Load() != 0 {
		t.Fatalf("exit did not join calls: %v %v active=%d", result.data, result.err, active.Load())
	}
	// A new invocation can use the permit after cancellation of queued and active work.
	if calls.Load() != 1 {
		t.Fatalf("canceled calls executed: %d", calls.Load())
	}

	writer, reader, done = exchangeFixture(t, e)
	_ = writer.Write(wire.Frame{Type: "call", ID: 1, Name: "hold", Arguments: json.RawMessage(`{}`)})
	response, err = wire.Read(reader)
	if err != nil || response.Error != nil || string(response.Data) != `{"text":"recovered"}` {
		t.Fatalf("permit leaked: %+v %v", response, err)
	}
	_ = writer.Write(wire.Frame{Type: "exit", Output: &builtin.ShellOutput{ExitCode: 0}})
	if result := receiveResult(t, done); result.err != nil {
		t.Fatal(result.err)
	}
}

func TestOversizedFrameRejectedBeforePayloadRead(t *testing.T) {
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], wire.MaxFrame+1)
	_, err := wire.Read(strings.NewReader(string(header[:])))
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("oversized frame tried to read payload: %v", err)
	}
}

type testIDs func(context.Context, string) (string, error)

func (f testIDs) Next(ctx context.Context, prefix string) (string, error) { return f(ctx, prefix) }

func TestNestedCallIdentityAllocation(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "allocation failure"
		}
		t.Run(name, func(t *testing.T) {
			const id = "inspect-brave-red-fox-1"
			var calls atomic.Int32
			inspect, err := tooltest.New("inspect", "inspect", func(c tool.Context, _ struct{}) (tool.TextResult, error) {
				calls.Add(1)
				if c.CallID != id || c.IDs == nil {
					t.Errorf("nested identity: %q", c.CallID)
				}
				return tool.TextResult{Text: c.CallID}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{inspect}})
			if err != nil {
				t.Fatal(err)
			}
			ids := testIDs(func(ctx context.Context, prefix string) (string, error) {
				if ctx.Err() != nil || prefix != "inspect" {
					t.Errorf("allocation context or prefix: %q %v", prefix, ctx.Err())
				}
				if fail {
					return "", errors.New("authority unavailable")
				}
				return id, nil
			})
			writer, reader, done := exchangeFixtureWithIDs(t, e, ids)
			if err := writer.Write(wire.Frame{Type: "call", ID: 1, Name: "inspect", Arguments: json.RawMessage(`{}`)}); err != nil {
				t.Fatal(err)
			}
			response, err := wire.Read(reader)
			if err != nil || response.ID != 1 {
				t.Fatalf("transport result: %+v %v", response, err)
			}
			if fail {
				if response.Error == nil || response.Error.Message != "authority unavailable" || calls.Load() != 0 {
					t.Fatalf("allocation failure ran tool: %+v calls=%d", response, calls.Load())
				}
			} else if response.Error != nil || string(response.Data) != `{"text":"`+id+`"}` || calls.Load() != 1 {
				t.Fatalf("nested result: %+v calls=%d", response, calls.Load())
			}
			if err := writer.Write(wire.Frame{Type: "exit", Output: &builtin.ShellOutput{ExitCode: 0}}); err != nil {
				t.Fatal(err)
			}
			if result := receiveResult(t, done); result.err != nil {
				t.Fatal(result.err)
			}
		})
	}
}
