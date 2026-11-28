// Command benchmark measures a synthetic native tracing pipeline without inference.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/telemetry/jsontrace"
	"github.com/tfukaza/zenloop/sdk/telemetry/oteladapter"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func cpu() float64 {
	var r syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &r); err != nil {
		panic(err)
	}
	return float64(r.Utime.Sec+r.Stime.Sec) + float64(r.Utime.Usec+r.Stime.Usec)/1e6
}
func main() {
	payload := flag.Int("payload-bytes", 0, "captured synthetic field bytes")
	allowErrors := flag.Bool("allow-export-errors", false, "report receiver failure instead of exiting")
	responseStatus := flag.Int("receiver-status", 200, "test receiver HTTP status")
	mode := flag.String("mode", "disabled", "disabled,json,otel,both")
	rate := flag.Int("rate", 1000, "operations/second; zero measures idle")
	seconds := flag.Float64("seconds", 3, "measurement duration")
	receiver := flag.String("receiver", "", "run an OTLP test receiver on this address")
	flag.Parse()
	if *receiver != "" {
		http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
			w.Header().Set("Content-Type", "application/x-protobuf")
			w.WriteHeader(*responseStatus)
		})
		if err := http.ListenAndServe(*receiver, nil); err != nil {
			panic(err)
		}
		return
	}
	ctx := context.Background()
	var processors []tracing.Processor
	if *mode == "json" || *mode == "both" {
		processors = append(processors, jsontrace.NewProcessor(io.Discard, jsontrace.WithStarts(false)))
	}
	if *mode == "otel" || *mode == "both" {
		p, err := oteladapter.NewEnvironmentProcessor(ctx, oteladapter.Config{ServiceName: "zenloop-benchmark"})
		if err != nil {
			panic(err)
		}
		processors = append(processors, p)
	}
	var p *tracing.Provider
	if len(processors) > 0 {
		var err error
		p, err = tracing.NewProvider(tracing.Config{Processors: processors, Logger: slog.New(slog.DiscardHandler), Content: tracing.ContentConfig{ToolArguments: *payload > 0}})
		if err != nil {
			panic(err)
		}
	}
	ctx, trace := p.StartTrace(ctx, "benchmark")
	operation := tracing.Operation{Name: "read_file", Kind: "tool", Attributes: map[string]string{"session_id": "session-123", "agent_id": "root-456", "task_id": "task-789", "tool": "read_file", "execution_mode": "local", "call_id": "call-123", "purpose": "benchmark", "provider": "synthetic"}}
	result := tracing.Result{Outcome: "success", Attributes: map[string]string{"invoked": "true"}, Measurements: map[string]float64{"tool.input_bytes": 128, "tool.output_bytes": 1024}}
	if *payload > 0 {
		if text, ok := p.Capture(ctx, "tool_arguments", strings.Repeat("x", *payload)); ok {
			operation.Attributes["content.tool_arguments"] = text
		}
	}
	exportErrors := 0
	emit := func() { _, span := p.StartSpan(ctx, operation); span.End(result) }
	for range 128 {
		emit()
	}
	warmup, warmupCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer warmupCancel()
	if err := p.ForceFlush(warmup); err != nil {
		if !*allowErrors {
			panic(err)
		}
		exportErrors++
	}
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	fmt.Printf("READY %d\n", os.Getpid())
	startCPU := cpu()
	start := time.Now()
	n := 0
	if *rate == 0 {
		time.Sleep(time.Duration(*seconds * float64(time.Second)))
	} else {
		ticker := time.NewTicker(10 * time.Millisecond)
		for time.Since(start).Seconds() < *seconds {
			<-ticker.C
			target := int(time.Since(start).Seconds() * float64(*rate))
			for n < target {
				emit()
				n++
			}
		}
		ticker.Stop()
	}
	cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.ForceFlush(cleanup); err != nil {
		if !*allowErrors {
			panic(err)
		}
		exportErrors++
	}
	elapsed := time.Since(start).Seconds()
	used := cpu() - startCPU
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	runtime.GC()
	var retained runtime.MemStats
	runtime.ReadMemStats(&retained)
	trace.End()
	if err := p.Shutdown(cleanup); err != nil {
		if !*allowErrors {
			panic(err)
		}
		exportErrors++
	}
	if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"mode": *mode, "payload_bytes": *payload, "export_errors": exportErrors, "rate": *rate, "operations": n, "wall_s": elapsed, "cpu_pct_one_core": 100 * used / elapsed, "allocated_bytes": after.TotalAlloc - before.TotalAlloc, "retained_heap_mib": float64(retained.HeapAlloc) / (1 << 20), "goroutines": runtime.NumGoroutine()}); err != nil {
		panic(err)
	}
}
