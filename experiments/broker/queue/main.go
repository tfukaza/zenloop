// Command queue measures broker mechanics without sessions, histories or models.
// Inspired by Kaleado/nqueue and Kaleado/nchat; independently implemented in Go.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tfukaza/zenloop/code/brokerclient"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
)

type memory struct {
	HeapAlloc, HeapInuse, StackInuse, TotalAlloc, Mallocs, HighWaterRSS uint64
	Goroutines                                                          int
}

func snapshot() memory {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	hwm := uint64(usage.Maxrss)
	if runtime.GOOS == "linux" {
		hwm *= 1024
	}
	return memory{m.HeapAlloc, m.HeapInuse, m.StackInuse, m.TotalAlloc, m.Mallocs, hwm, runtime.NumGoroutine()}
}

type reply struct {
	Kind    string  `json:"kind"`
	Error   string  `json:"error,omitempty"`
	Count   int     `json:"count"`
	Seconds float64 `json:"seconds"`
	Memory  memory  `json:"memory"`
}

type workload struct {
	broker          messaging.Broker
	sender          messaging.Agent
	readers         []messaging.Agent
	queue           messaging.QueueID
	recipientID     string
	ids             []messaging.MessageID
	size, count     int
	filled, drained bool
}

func body(sequence, size int) string {
	return fmt.Sprintf("%08d:", sequence) + strings.Repeat(string(byte('a'+sequence%26)), size-9)
}

func validateBody(value string, sequence, size int) error {
	if size < 9 || len(value) != size || value[8] != ':' {
		return errors.New("invalid body length or separator")
	}
	n, err := strconv.Atoi(value[:8])
	if err != nil || n != sequence {
		return errors.New("invalid body sequence")
	}
	for i := 0; i < 8; i++ {
		if value[i] < '0' || value[i] > '9' {
			return errors.New("invalid sequence encoding")
		}
	}
	for i := 9; i < len(value); i++ {
		if value[i] != byte('a'+sequence%26) {
			return errors.New("corrupted body")
		}
	}
	return nil
}

func (w *workload) verify(message messaging.Message, sequence int) error {
	if sequence < 0 || sequence >= len(w.ids) || message.ID != w.ids[sequence] || message.From != w.sender.ID() || message.Queue != w.queue || message.Urgency != messaging.Normal {
		return errors.New("unexpected delivery identity, order or urgency")
	}
	return validateBody(message.Body, sequence, w.size)
}

var readOptions = messaging.ReadOptions{MaxMessages: 64, MaxBytes: 256 << 10}

func (w *workload) fill(ctx context.Context) (int, error) {
	if w.filled {
		return 0, errors.New("already filled")
	}
	seen := make(map[messaging.MessageID]bool, w.count)
	for sequence := range w.count {
		out := messaging.Outgoing{Body: body(sequence, w.size), Urgency: messaging.Normal}
		var receipt messaging.Receipt
		var err error
		if w.recipientID != "" {
			receipt, err = w.sender.Send(ctx, w.recipientID, out)
		} else {
			receipt, err = w.sender.Publish(ctx, w.queue, out)
		}
		if err != nil {
			return 0, err
		}
		if receipt.MessageID == "" || seen[receipt.MessageID] || receipt.Queue != w.queue || receipt.Recipients != len(w.readers) {
			return 0, errors.New("invalid publication receipt")
		}
		seen[receipt.MessageID] = true
		w.ids = append(w.ids, receipt.MessageID)
	}
	w.filled = true
	return w.count, nil
}

func (w *workload) drain(ctx context.Context) (int, error) {
	if !w.filled || w.drained {
		return 0, errors.New("drain requires a fresh filled workload")
	}
	total := 0
	for _, reader := range w.readers {
		sequence := 0
		for sequence < w.count {
			validated := 0
			n, err := reader.Consume(ctx, readOptions, func(_ context.Context, messages []messaging.Message) error {
				for _, message := range messages {
					if err := w.verify(message, sequence); err != nil {
						return err
					}
					sequence++
					validated++
				}
				return nil
			})
			if err != nil {
				return 0, err
			}
			if n == 0 || n != validated {
				return 0, errors.New("consume made no progress or count disagrees")
			}
			total += n
		}
		remaining, err := reader.Peek(ctx, readOptions)
		if err != nil || len(remaining) != 0 {
			return 0, fmt.Errorf("leftover messages=%d: %w", len(remaining), err)
		}
	}
	w.drained = true
	return total, nil
}

func (w *workload) empty(ctx context.Context) (int, error) {
	if !w.drained {
		return 0, errors.New("empty reads require completed drain")
	}
	for i := range 128 {
		n, err := w.readers[i%len(w.readers)].Consume(ctx, readOptions, func(context.Context, []messaging.Message) error {
			return errors.New("empty read unexpectedly called handler")
		})
		if err != nil || n != 0 {
			return 0, fmt.Errorf("nonempty read count=%d: %w", n, err)
		}
	}
	return 128, nil
}

func setup(ctx context.Context, mode, socket, scenario string, size, count int) (*workload, error) {
	if (mode != "embedded" && mode != "remote") || (scenario != "direct" && scenario != "fanout") || (size != 1024 && size != 16384) || count < 1 || count > 128 {
		return nil, errors.New("invalid mode, scenario, payload size or count")
	}
	w := &workload{size: size, count: count}
	var err error
	if mode == "embedded" {
		w.broker, err = embedded.New(ctx, messaging.Config{Limits: messaging.Limits{MaxAgents: 512, MaxChannels: 64, MaxPendingMessages: 4096, MaxPendingBytes: 32 << 20, MaxInboxMessages: 256, MaxInboxBytes: 4 << 20, MaxMessageBytes: 64 << 10}})
	} else {
		w.broker, err = brokerclient.New(ctx, brokerclient.Config{SocketPath: socket, Namespace: "demo"})
	}
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = w.broker.Close(cleanup)
		}
	}()
	w.sender, err = w.broker.Register(ctx, "sender")
	if err != nil {
		return nil, err
	}
	recipients := 1
	if scenario == "fanout" {
		recipients = 32
	}
	for i := range recipients {
		reader, err := w.broker.Register(ctx, fmt.Sprintf("reader-%d", i))
		if err != nil {
			return nil, err
		}
		w.readers = append(w.readers, reader)
		if scenario == "fanout" {
			if i == 0 {
				w.queue, err = reader.CreateChannel(ctx, "benchmark", messaging.ChannelOptions{})
			} else {
				_, err = reader.Subscribe(ctx, "benchmark", messaging.ChannelOptions{})
			}
			if err != nil {
				return nil, err
			}
		} else {
			w.queue = reader.Inbox()
			w.recipientID = reader.ID()
		}
	}
	ready = true
	return w, nil
}

func profile(directory string) (func() error, error) {
	if directory == "" {
		return func() error { return nil }, nil
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	cpu, err := os.Create(filepath.Join(directory, "cpu.pprof"))
	if err != nil {
		return nil, err
	}
	if err := pprof.StartCPUProfile(cpu); err != nil {
		cpu.Close()
		return nil, err
	}
	return func() error {
		pprof.StopCPUProfile()
		if err := cpu.Close(); err != nil {
			return err
		}
		for _, name := range []string{"heap", "allocs"} {
			f, err := os.Create(filepath.Join(directory, name+".pprof"))
			if err != nil {
				return err
			}
			err = pprof.Lookup(name).WriteTo(f, 0)
			closeErr := f.Close()
			if err != nil || closeErr != nil {
				return errors.Join(err, closeErr)
			}
		}
		return nil
	}, nil
}

func run() (err error) {
	mode := flag.String("mode", "embedded", "embedded or remote")
	socket := flag.String("socket", "", "Broker Unix socket")
	scenario := flag.String("scenario", "direct", "direct or fanout")
	size := flag.Int("bytes", 1024, "1024 or 16384 body bytes")
	count := flag.Int("count", 128, "1..128 publications")
	profiles := flag.String("profile-dir", "", "diagnostic CPU/heap/allocation profiles")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	w, err := setup(ctx, *mode, *socket, *scenario, *size, *count)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		err = errors.Join(err, w.broker.Close(cleanup))
	}()
	finish, err := profile(*profiles)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, finish()) }()
	encoder := json.NewEncoder(os.Stdout)
	if err := encoder.Encode(reply{Kind: "ready", Memory: snapshot()}); err != nil {
		return err
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 1024), 4096)
	for scanner.Scan() {
		var command struct {
			Kind string `json:"kind"`
		}
		decoder := json.NewDecoder(strings.NewReader(scanner.Text()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&command); err != nil {
			return err
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return errors.New("trailing command data")
		}
		if command.Kind == "close" {
			return nil
		}
		commandCtx, stop := context.WithTimeout(ctx, 120*time.Second)
		start := time.Now()
		r := reply{Kind: command.Kind}
		switch command.Kind {
		case "stats":
		case "fill":
			r.Count, err = w.fill(commandCtx)
		case "drain":
			r.Count, err = w.drain(commandCtx)
		case "empty":
			r.Count, err = w.empty(commandCtx)
		default:
			err = errors.New("unknown command")
		}
		r.Seconds = time.Since(start).Seconds()
		stop()
		if err != nil {
			r.Error = err.Error()
		}
		if command.Kind == "stats" {
			r.Memory = snapshot()
		}
		if writeErr := encoder.Encode(r); writeErr != nil {
			return errors.Join(err, writeErr)
		}
		if err != nil {
			return err
		}
	}
	return scanner.Err()
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
