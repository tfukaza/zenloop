// Command measure-client is a deterministic resource probe, not an SDK feature.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/code/brokerclient"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
)

type noInference struct{}

func (noInference) ModelID() string { return "test" }

func (noInference) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{}, errors.New("probe must not call inference")
}

type command struct {
	Kind         string
	Channel      messaging.QueueID
	Name         string
	AgentIDs     []string
	From         string
	Bytes, Count int
}
type reply struct {
	AgentIDs   []string
	Channel    messaging.QueueID
	Deliveries int
	MaxMicros  float64
	Sender     string
	Goroutines int
	Seconds    float64
	P95Micros  float64
	Error      string
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	mode := flag.String("mode", "disabled", "disabled, embedded or remote")
	agents := flag.Int("agents", 1, "logical agents")
	socket := flag.String("socket", "", "ZenLoop Code Message Broker socket")
	flag.Parse()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if *agents < 1 {
		return errors.New("positive agents required")
	}
	var broker messaging.Broker
	var err error
	switch *mode {
	case "disabled":
	case "embedded":
		broker, err = embedded.New(ctx, messaging.Config{Limits: messaging.Limits{MaxAgents: 512, MaxChannels: 1, MaxPendingMessages: 4096, MaxPendingBytes: 32 << 20, MaxInboxMessages: 256, MaxInboxBytes: 4 << 20, MaxMessageBytes: 64 << 10}})
	case "remote":
		broker, err = brokerclient.New(ctx, brokerclient.Config{SocketPath: *socket, Namespace: "demo"})
	default:
		return errors.New("unknown mode")
	}
	if err != nil {
		return err
	}
	if broker != nil {
		defer broker.Close(context.Background())
	}
	var sessions []*sdk.Session
	defer func() {
		for _, s := range sessions {
			_ = s.Close(context.Background())
		}
	}()
	var readers []messaging.Agent
	var sender messaging.Agent
	info := reply{}
	for i := range *agents {
		s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: noInference{}}}, sdk.SessionConfig{})
		if err != nil {
			return err
		}
		sessions = append(sessions, s)
		if broker != nil {
			a, err := broker.Register(ctx, fmt.Sprintf("%d-reader-%d", os.Getpid(), i))
			if err != nil {
				return err
			}
			readers = append(readers, a)
			info.AgentIDs = append(info.AgentIDs, a.ID())
		}
	}
	if broker != nil {
		sender, err = broker.Register(ctx, fmt.Sprintf("%d-sender", os.Getpid()))
		if err != nil {
			return err
		}
		info.Sender = sender.ID()
	}
	encoder := json.NewEncoder(os.Stdout)
	info.Goroutines = runtime.NumGoroutine()
	if err = encoder.Encode(info); err != nil {
		return err
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		var cmd command
		if err = json.Unmarshal(scanner.Bytes(), &cmd); err != nil {
			return err
		}
		r := reply{Goroutines: runtime.NumGoroutine()}
		switch cmd.Kind {
		case "stats":
		case "create_channel":
			if len(readers) == 0 {
				err = errors.New("creation needs a registered reader")
			} else {
				r.Channel, err = readers[0].CreateChannel(ctx, cmd.Name, messaging.ChannelOptions{})
			}
		case "subscribe":
			for _, a := range readers {
				r.Channel, err = a.Subscribe(ctx, cmd.Name, messaging.ChannelOptions{})
				if err != nil {
					break
				}
			}
		case "peek":
			for _, a := range readers {
				_, err = a.Peek(ctx, messaging.ReadOptions{MaxMessages: 64, MaxBytes: 256 << 10})
				if err != nil {
					break
				}
			}
		case "publish":
			r, err = publish(ctx, cmd, sender)
		case "drain":
			r, err = drain(ctx, cmd, readers)
		case "traffic":
			if sender == nil {
				return errors.New("traffic requires messaging")
			}
			if len(cmd.AgentIDs) == 0 {
				cmd.AgentIDs = info.AgentIDs
				cmd.From = info.Sender
			}
			r, err = traffic(ctx, cmd, sender, readers)
		default:
			return errors.New("unknown probe command")
		}
		if err != nil {
			r.Error = err.Error()
		}
		if err = encoder.Encode(r); err != nil {
			return err
		}
	}
	return scanner.Err()
}
func traffic(parent context.Context, cmd command, sender messaging.Agent, readers []messaging.Agent) (reply, error) {
	if len(cmd.AgentIDs) != len(readers) {
		return reply{}, errors.New("invalid destination count")
	}
	start := time.Now()
	if _, err := publish(parent, cmd, sender); err != nil {
		return reply{}, err
	}
	r, err := drain(parent, cmd, readers)
	r.Seconds = time.Since(start).Seconds()
	return r, err
}

func publish(parent context.Context, cmd command, sender messaging.Agent) (reply, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if sender == nil || cmd.Bytes < 30 || cmd.Bytes > 64<<10 || cmd.Count < 1 || cmd.Count > 4096 || (cmd.Channel == "" && len(cmd.AgentIDs) == 0) {
		return reply{}, errors.New("invalid publication workload")
	}
	pad := strings.Repeat("x", cmd.Bytes-30)
	start := time.Now()
	for i := range cmd.Count {
		out := messaging.Outgoing{Body: fmt.Sprintf("%08d:%020d:", i, time.Now().UnixNano()) + pad}
		var err error
		if cmd.Channel != "" {
			_, err = sender.Publish(ctx, cmd.Channel, out)
		} else {
			_, err = sender.Send(ctx, cmd.AgentIDs[i%len(cmd.AgentIDs)], out)
		}
		if err != nil {
			return reply{}, err
		}
	}
	return reply{Goroutines: runtime.NumGoroutine(), Seconds: time.Since(start).Seconds()}, nil
}

func drain(parent context.Context, cmd command, readers []messaging.Agent) (reply, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if len(readers) == 0 || cmd.Count < 1 || cmd.Count > 4096 || cmd.Bytes < 30 {
		return reply{}, errors.New("invalid drain workload")
	}
	start := time.Now()
	var latencies []int64
	for index, a := range readers {
		expected, step, destination := index, len(readers), a.Inbox()
		if cmd.Channel != "" {
			expected, step, destination = 0, 1, cmd.Channel
		}
		for expected < cmd.Count {
			_, err := a.Consume(ctx, messaging.ReadOptions{MaxMessages: 64, MaxBytes: 256 << 10, Wait: true}, func(_ context.Context, ms []messaging.Message) error {
				for _, m := range ms {
					if m.From != cmd.From || m.Queue != destination || len(m.Body) != cmd.Bytes || m.ID == "" {
						return errors.New("invalid delivery identity/body size")
					}
					sequence, err := strconv.Atoi(m.Body[:8])
					if err != nil || sequence != expected {
						return fmt.Errorf("delivery sequence %q, want %d", m.Body[:8], expected)
					}
					sent, err := strconv.ParseInt(m.Body[9:29], 10, 64)
					if err != nil {
						return err
					}
					for i := 30; i < len(m.Body); i++ {
						if m.Body[i] != 'x' {
							return errors.New("corrupted body")
						}
					}
					latencies = append(latencies, time.Now().UnixNano()-sent)
					expected += step
				}
				return nil
			})
			if err != nil {
				return reply{}, err
			}
		}
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	return reply{Goroutines: runtime.NumGoroutine(), Seconds: time.Since(start).Seconds(), Deliveries: len(latencies), P95Micros: float64(latencies[(len(latencies)-1)*95/100]) / 1000, MaxMicros: float64(latencies[len(latencies)-1]) / 1000}, nil
}
