// Worker protocol uses blocking stdin and queue reads. Timers pace test traffic;
// no timer checks for messages. Measurement sampling lives in the parent runner.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	messaging "github.com/tfukaza/zenloop/experiments/messaging"
	"github.com/tfukaza/zenloop/experiments/messaging/internal/host"
)

type command struct {
	Op          string
	Count, Size int
	PaceUS      int
}
type trial struct {
	mu          sync.Mutex
	next        []int
	latency     []int64
	consumed    int
	count       int
	size        int
	startNS     int64
	finishNS    int64
	publishedNS int64
	pause       chan struct{}
	finished    chan struct{}
}

type worker struct {
	q                        messaging.Queue
	ctx                      context.Context
	index, agents, processes int
	mu                       sync.Mutex
	current                  *trial
	errors                   chan error
	wg                       sync.WaitGroup
}

func main() {
	mode := flag.String("backend", "disabled", "disabled, embedded, valkey-default, valkey-tuned")
	address := flag.String("address", "127.0.0.1:6379", "Valkey address")
	namespace := flag.String("namespace", "bench", "isolated trial namespace")
	agents := flag.Int("agents", 1, "SDK sessions/receivers in this process")
	index := flag.Int("index", 0, "process index")
	processes := flag.Int("processes", 1, "process count")
	flag.Parse()
	if err := run(*mode, *address, *namespace, *agents, *index, *processes); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(mode, address, namespace string, agents, index, processes int) error {
	if agents < 1 || index < 0 || processes < 1 || index >= processes {
		return errors.New("invalid topology")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sessions, err := host.New(ctx, agents)
	if err != nil {
		return err
	}
	defer host.Close(context.Background(), sessions)
	w := &worker{ctx: ctx, index: index, agents: agents, processes: processes, errors: make(chan error, agents)}
	if mode != "disabled" {
		names := make([]string, agents*processes)
		for i := range names {
			names[i] = strconv.Itoa(i)
		}
		l := messaging.Limits{Messages: 8192, Bytes: 128 << 20, InboxMessages: 1024, InboxBytes: 32 << 20, MessageBytes: 16 << 10}
		if mode == "embedded" && processes != 1 {
			return errors.New("embedded IPC unsupported")
		}
		w.q, err = newQueue(ctx, mode, address, namespace, names, l)
		if err != nil {
			return err
		}
		defer func() { cancel(); w.q.Close(); w.wg.Wait() }()
		for a := range agents {
			w.wg.Go(func() { w.consume(a) })
		}
	}
	out := json.NewEncoder(os.Stdout)
	if err = out.Encode(map[string]any{"event": "ready", "stats": host.Stats()}); err != nil {
		return err
	}
	in := json.NewDecoder(os.Stdin)
	for {
		var cmd command
		if err = in.Decode(&cmd); err != nil {
			return err
		}
		if cmd.Op == "stop" {
			return nil
		}
		result := map[string]any{"event": cmd.Op}
		switch cmd.Op {
		case "stats":
			result["stats"] = host.Stats()
		case "prepare":
			if w.q == nil || cmd.Count < 1 || cmd.Size < 64 || cmd.Size > 16<<10 {
				return errors.New("invalid prepare")
			}
			w.mu.Lock()
			w.current = &trial{next: make([]int, agents), count: cmd.Count, size: cmd.Size, finished: make(chan struct{}), pause: make(chan struct{})}
			w.mu.Unlock()
		case "fill":
			if err = w.publish(cmd); err != nil {
				return err
			}
			result["stats"] = host.Stats()
		case "release":
			w.mu.Lock()
			tr := w.current
			w.mu.Unlock()
			if tr == nil {
				return errors.New("no trial")
			}
			tr.startNS = time.Now().UnixNano()
			close(tr.pause)
		case "drain":
			result, err = w.wait()
			if err != nil {
				return err
			}
			result["event"] = "drain"
		case "run":
			w.mu.Lock()
			tr := w.current
			w.mu.Unlock()
			if tr == nil {
				return errors.New("no trial")
			}
			tr.mu.Lock()
			tr.startNS = time.Now().UnixNano()
			tr.mu.Unlock()
			close(tr.pause)
			if err = w.publish(cmd); err != nil {
				return err
			}
			tr.mu.Lock()
			tr.publishedNS = time.Now().UnixNano()
			tr.mu.Unlock()
			result, err = w.wait()
			if err != nil {
				return err
			}
			result["event"] = "run"
		default:
			return fmt.Errorf("unknown command %q", cmd.Op)
		}
		if err = out.Encode(result); err != nil {
			return err
		}
	}
}

func (w *worker) consume(a int) {
	name := strconv.Itoa(w.index*w.agents + a)
	for w.ctx.Err() == nil {
		var tr *trial
		batchCount := 0
		err := w.q.Consume(w.ctx, name, 8, func(ctx context.Context, batch []messaging.Message) error {
			w.mu.Lock()
			tr = w.current
			w.mu.Unlock()
			if tr == nil {
				return errors.New("message before prepare")
			}
			select {
			case <-tr.pause:
			case <-ctx.Done():
				return ctx.Err()
			}
			tr.mu.Lock()
			defer tr.mu.Unlock()
			previous := (w.index + w.processes - 1) % w.processes
			for _, m := range batch {
				expected := fmt.Sprintf("%d:%d:%d", previous, a, tr.next[a])
				if m.ID != expected || len(m.Body) != tr.size || !strings.HasPrefix(m.Body, expected+"|") || strings.Count(m.Body[len(expected)+1:], string(rune('a'+tr.next[a]%26))) != tr.size-len(expected)-1 {
					return fmt.Errorf("message mismatch got %q expected %q", m.ID, expected)
				}
				tr.next[a]++
				tr.latency = append(tr.latency, time.Now().UnixNano()-m.SentAt)
			}
			batchCount = len(batch)
			return nil
		})
		if err != nil {
			if w.ctx.Err() == nil {
				w.errors <- err
			}
			return
		}
		tr.mu.Lock()
		tr.consumed += batchCount
		if tr.consumed == tr.count*w.agents {
			tr.finishNS = time.Now().UnixNano()
			select {
			case <-tr.finished:
			default:
				close(tr.finished)
			}
		}
		tr.mu.Unlock()
	}
}

func (w *worker) publish(cmd command) error {
	if cmd.Count < 1 || cmd.Size < 64 || cmd.Size > 16<<10 {
		return errors.New("invalid publish workload")
	}
	var timer *time.Ticker
	if cmd.PaceUS > 0 {
		timer = time.NewTicker(time.Duration(cmd.PaceUS) * time.Microsecond)
		defer timer.Stop()
	}
	for i := range cmd.Count {
		for a := range w.agents {
			if timer != nil {
				select {
				case <-timer.C:
				case <-w.ctx.Done():
					return w.ctx.Err()
				}
			}
			id := fmt.Sprintf("%d:%d:%d", w.index, a, i)
			body := id + "|" + strings.Repeat(string(rune('a'+i%26)), cmd.Size-len(id)-1)
			target := strconv.Itoa(((w.index+1)%w.processes)*w.agents + a)
			if err := w.q.Publish(w.ctx, target, messaging.Message{ID: id, From: strconv.Itoa(w.index), Body: body, SentAt: time.Now().UnixNano()}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *worker) wait() (map[string]any, error) {
	w.mu.Lock()
	tr := w.current
	w.mu.Unlock()
	if tr == nil {
		return nil, errors.New("no trial")
	}
	select {
	case <-tr.finished:
	case err := <-w.errors:
		return nil, err
	case <-time.After(30 * time.Second):
		return nil, errors.New("delivery timeout")
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	lat := append([]int64(nil), tr.latency...)
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	if len(lat) != tr.count*w.agents {
		return nil, errors.New("incomplete delivery")
	}
	for a := range w.agents {
		pending, err := w.q.Peek(w.ctx, strconv.Itoa(w.index*w.agents+a), 1)
		if err != nil {
			return nil, err
		}
		if len(pending) != 0 {
			return nil, errors.New("throughput finished before ACK")
		}
	}
	quant := func(p float64) int64 { return lat[min(len(lat)-1, int(float64(len(lat)-1)*p))] }
	return map[string]any{"count": tr.consumed, "start_ns": tr.startNS, "finish_ns": max(tr.finishNS, tr.publishedNS), "latency_ns": map[string]int64{"p50": quant(.50), "p95": quant(.95), "p99": quant(.99)}, "stats": host.Stats()}, nil
}
