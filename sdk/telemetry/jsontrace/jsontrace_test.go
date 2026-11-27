package jsontrace_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/telemetry/jsontrace"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

func TestJSONPreservesMetadataAndWholeConcurrentRecords(t *testing.T) {
	var out bytes.Buffer
	processor := jsontrace.NewProcessor(&out)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			processor.OnSpanEnd(t.Context(), tracing.SpanSnapshot{Operation: tracing.Operation{Name: "tool", Attributes: map[string]string{"start": "value"}}, Result: tracing.Result{Outcome: "success", Attributes: map[string]string{"end": "value"}, Measurements: map[string]float64{"calls": 2}}})
		})
	}
	wg.Wait()
	processor.OnEvent(t.Context(), tracing.Event{Kind: "usage", Attributes: map[string]string{"model": "test"}})
	dec := json.NewDecoder(&out)
	for i := range 17 {
		var record struct {
			Kind string `json:"kind"`
			Data struct {
				Operation struct {
					Attributes map[string]string `json:"attributes"`
				} `json:"operation"`
				Result struct {
					Attributes   map[string]string  `json:"result_attributes"`
					Measurements map[string]float64 `json:"measurements"`
				} `json:"result"`
				Attributes map[string]string `json:"attributes"`
			} `json:"data"`
		}
		if err := dec.Decode(&record); err != nil {
			t.Fatal(err)
		}
		if i < 16 {
			if record.Kind != "span.completed" || record.Data.Operation.Attributes["start"] != "value" || record.Data.Result.Attributes["end"] != "value" || record.Data.Result.Measurements["calls"] != 2 {
				t.Fatalf("lost span record: %#v", record)
			}
		} else if record.Kind != "event" || record.Data.Attributes["model"] != "test" {
			t.Fatalf("lost event metadata: %#v", record)
		}
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		t.Fatalf("extra JSON: %v", err)
	}
}

type failingWriter struct {
	err   error
	short bool
}

func (w failingWriter) Write(b []byte) (int, error) {
	if w.short {
		return len(b) - 1, nil
	}
	return 0, w.err
}
func TestWriteErrorsSurviveFlushAndShutdown(t *testing.T) {
	sentinel := errors.New("writer failed")
	for _, tc := range []struct {
		name   string
		writer io.Writer
		want   error
	}{{"failure", failingWriter{err: sentinel}, sentinel}, {"short", failingWriter{short: true}, io.ErrShortWrite}} {
		t.Run(tc.name, func(t *testing.T) {
			p := jsontrace.NewProcessor(tc.writer)
			p.OnEvent(t.Context(), tracing.Event{})
			if err := p.ForceFlush(context.Background()); !errors.Is(err, tc.want) {
				t.Fatalf("flush=%v", err)
			}
			if err := p.Shutdown(context.Background()); !errors.Is(err, tc.want) {
				t.Fatalf("shutdown=%v", err)
			}
		})
	}
}

type blockedWriter struct{ entered, release chan struct{} }

func (w blockedWriter) Write(data []byte) (int, error) {
	close(w.entered)
	<-w.release
	return len(data), nil
}
func TestFlushContextBoundsWaitingForBlockedWrite(t *testing.T) {
	writer := blockedWriter{entered: make(chan struct{}), release: make(chan struct{})}
	p := jsontrace.NewProcessor(writer)
	writeDone, flushStopped := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(writer.release) })
		for _, done := range []chan struct{}{writeDone, flushStopped} {
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("processor operation did not finish cleanup")
			}
		}
	})
	go func() { defer close(writeDone); p.OnEvent(t.Context(), tracing.Event{Kind: "blocked"}) }()
	select {
	case <-writer.entered:
	case <-time.After(time.Second):
		t.Fatal("writer did not enter")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result := make(chan error, 1)
	go func() { defer close(flushStopped); result <- p.ForceFlush(ctx) }()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("flush error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("flush did not honor context while write blocked")
	}
	releaseOnce.Do(func() { close(writer.release) })
	select {
	case <-writeDone:
	case <-time.After(time.Second):
		t.Fatal("write did not complete")
	}
	if err := p.ForceFlush(t.Context()); err != nil {
		t.Fatalf("canceled wait poisoned processor: %v", err)
	}
}

type contextFlusher struct {
	bytes.Buffer
	seen chan context.Context
}

func (w *contextFlusher) Flush(ctx context.Context) error {
	w.seen <- ctx
	<-ctx.Done()
	return ctx.Err()
}
func TestFlushForwardsContextToCooperativeWriter(t *testing.T) {
	writer := &contextFlusher{seen: make(chan context.Context, 1)}
	p := jsontrace.NewProcessor(writer)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.ForceFlush(ctx) }()
	select {
	case got := <-writer.seen:
		if got != ctx {
			t.Error("writer received different flush context")
		}
	case <-time.After(time.Second):
		t.Fatal("writer flush did not enter")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("flush error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cooperative flush did not stop")
	}
}

func TestStartFilteringPreservesCompletionsAndApplicationEvents(t *testing.T) {
	for _, starts := range []bool{false, true} {
		t.Run(fmt.Sprint(starts), func(t *testing.T) {
			var output bytes.Buffer
			p := jsontrace.NewProcessor(&output, jsontrace.WithStarts(starts))
			p.OnTraceStart(t.Context(), tracing.TraceSnapshot{})
			p.OnSpanStart(t.Context(), tracing.SpanSnapshot{})
			p.OnEvent(t.Context(), tracing.Event{Kind: "task_start"})
			p.OnEvent(t.Context(), tracing.Event{Kind: "application_start"})
			p.OnSpanEnd(t.Context(), tracing.SpanSnapshot{})
			p.OnTraceEnd(t.Context(), tracing.TraceSnapshot{})
			dec := json.NewDecoder(&output)
			var kinds []string
			for {
				var record struct {
					Kind string `json:"kind"`
					Data struct {
						Kind string `json:"kind"`
					} `json:"data"`
				}
				err := dec.Decode(&record)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if record.Kind == "event" {
					kinds = append(kinds, record.Data.Kind)
				} else {
					kinds = append(kinds, record.Kind)
				}
			}
			want := []string{"application_start", "span.completed", "trace.completed"}
			if starts {
				want = []string{"trace.started", "span.started", "task_start", "application_start", "span.completed", "trace.completed"}
			}
			if !reflect.DeepEqual(kinds, want) {
				t.Fatalf("records=%v want %v", kinds, want)
			}
		})
	}
}
