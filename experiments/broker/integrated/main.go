// Command integrated-probe runs isolated SDK workers or a scripted HTTP fixture.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tfukaza/zenloop/experiments/broker/internal/resourceprobe"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	role := flag.String("role", "worker", "worker or fixture")
	provider := flag.String("provider", "openai", "fake, openai, anthropic, google, inception")
	mode := flag.String("mode", "disabled", "disabled, embedded, remote")
	agents := flag.Int("agents", 1, "session-bound agent count")
	socket := flag.String("socket", "", "Zenloop Code Message Broker Unix socket")
	fixtureURL := flag.String("fixture", "", "local scripted HTTP fixture URL")
	transcripts := flag.String("transcript-dir", "", "optional disk transcripts")
	profiles := flag.String("profile-dir", "", "diagnostics only; timings are instrumented")
	compaction := flag.Bool("compaction", false, "run real no-op compaction policy with fake models")
	toolBytes := flag.Int("tool-bytes", 4096, "deterministic tool payload bytes: 4096 or 65536")
	replayBytes := flag.Int("replay-bytes", 0, "opaque blob bytes; defaults to 0 fake, 1024 native")
	fileTool := flag.String("file-tool", "", "optional deterministic file of tool-bytes x bytes")
	events := flag.String("events", "", "diagnostic JSONL event path")
	tracePath := flag.String("trace", "", "diagnostic Go execution trace path")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *role == "fixture" {
		return serveFixture(ctx)
	}
	if *role != "worker" {
		return fmt.Errorf("unknown role %q", *role)
	}
	w, err := resourceprobe.NewWorker(ctx, resourceprobe.WorkerConfig{Compaction: *compaction, Provider: *provider, Mode: *mode, Agents: *agents, Socket: *socket, Fixture: *fixtureURL, TranscriptDir: *transcripts, ProfileDir: *profiles, ToolBytes: *toolBytes, ReplayBytes: *replayBytes, FileTool: *fileTool, Events: *events, Trace: *tracePath})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = w.Close(cleanup)
	}()
	encoder := json.NewEncoder(os.Stdout)
	if err = encoder.Encode(w.Ready()); err != nil {
		return err
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		var command resourceprobe.Command
		if err = json.Unmarshal(scanner.Bytes(), &command); err != nil {
			return err
		}
		commandCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		reply, executeErr := w.Execute(commandCtx, command)
		cancel()
		if err = encoder.Encode(reply); err != nil {
			return err
		}
		if executeErr != nil {
			return executeErr
		}
		if command.Kind == "close" {
			return nil
		}
	}
	return scanner.Err()
}
func serveFixture(ctx context.Context) error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	fixture := resourceprobe.NewFixture()
	server := &http.Server{Handler: fixture, ConnState: fixture.ConnState, ReadHeaderTimeout: 5 * time.Second}
	if err = json.NewEncoder(os.Stdout).Encode(map[string]any{"url": "http://" + listener.Addr().String()}); err != nil {
		_ = listener.Close()
		return err
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = server.Shutdown(shutdown)
		serveErr := <-done
		if err == nil {
			err = serveErr
		}
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
