// Command benchagent runs the arena's deterministic workload through Zenloop.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/credential"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type scenario struct {
	Kind            string   `json:"kind"`
	Turns           int      `json:"turns"`
	PromptBytes     int      `json:"prompt_bytes"`
	Targets         []int    `json:"targets"`
	Chunk           int      `json:"chunk"`
	CheckpointEvery int      `json:"checkpoint_every"`
	PauseSeconds    *float64 `json:"pause_seconds"`
	IdleSeconds     *float64 `json:"idle_seconds"`
}

type event struct {
	Phase string `json:"phase"`
	N     int    `json:"n,omitempty"`
	Bytes int    `json:"bytes,omitempty"`
	Turn  int    `json:"turn,omitempty"`
}

type pauseFunc func(context.Context, time.Duration) error

func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func repeatPayload(seed string, size int) string {
	if size == 0 {
		return ""
	}
	return strings.Repeat(seed, size/len(seed)+1)[:size]
}
func userPrompt(index, size int) string {
	return repeatPayload(fmt.Sprintf("BENCH-%08d The quick brown fox reads deterministic text. ", index), size)
}
func echoPayload(size int, nonce string) string {
	return repeatPayload("ECHO-"+nonce+" deterministic tool output payload. ", size)
}

func (s scenario) validate() error {
	if s.Turns < 0 || s.PromptBytes < 0 || s.CheckpointEvery < 0 {
		return fmt.Errorf("scenario sizes and counts must be nonnegative")
	}
	for _, seconds := range []*float64{s.PauseSeconds, s.IdleSeconds} {
		if seconds != nil && (*seconds < 0 || *seconds > float64((1<<63-1)/int64(time.Second))) {
			return fmt.Errorf("scenario duration is out of range")
		}
	}
	switch s.Kind {
	case "", "turns", "startup", "idle":
		return nil
	case "ramp":
		if s.Chunk <= 0 {
			return fmt.Errorf("ramp chunk must be positive")
		}
		previous := 0
		for _, target := range s.Targets {
			if target < previous {
				return fmt.Errorf("ramp targets must be nondecreasing and nonnegative")
			}
			previous = target
		}
		return nil
	default:
		return fmt.Errorf("unsupported scenario kind %q", s.Kind)
	}
}
func seconds(value *float64, fallback float64) time.Duration {
	if value != nil {
		fallback = *value
	}
	return time.Duration(fallback * float64(time.Second))
}

func drive(ctx context.Context, s scenario, send func(string) error, emit func(event) error, sleep pauseFunc) error {
	if err := emit(event{Phase: "initialized"}); err != nil {
		return err
	}
	if err := sleep(ctx, time.Second); err != nil {
		return err
	}
	checkpointPause := seconds(s.PauseSeconds, 2)
	switch s.Kind {
	case "startup":
		if err := sleep(ctx, time.Second); err != nil {
			return err
		}
	case "idle":
		if err := sleep(ctx, seconds(s.IdleSeconds, 60)); err != nil {
			return err
		}
	case "ramp":
		total, count := 0, 0
		current, haveCurrent := 0, false
		for _, target := range s.Targets {
			for total < target {
				if haveCurrent && current != target {
					if err := emit(event{Phase: "checkpoint", Bytes: current}); err != nil {
						return err
					}
					if err := sleep(ctx, checkpointPause); err != nil {
						return err
					}
				}
				current, haveCurrent = target, true
				size := min(s.Chunk, target-total)
				if err := send(userPrompt(total, size)); err != nil {
					return err
				}
				total += size
				count++
				if err := emit(event{Phase: "turn", N: count, Bytes: total}); err != nil {
					return err
				}
			}
		}
		if haveCurrent {
			if err := emit(event{Phase: "checkpoint", Bytes: current}); err != nil {
				return err
			}
			if err := sleep(ctx, checkpointPause); err != nil {
				return err
			}
		}
	default:
		for turn := 1; turn <= s.Turns; turn++ {
			if err := send(userPrompt(turn, s.PromptBytes)); err != nil {
				return err
			}
			if err := emit(event{Phase: "turn", N: turn}); err != nil {
				return err
			}
			if s.CheckpointEvery > 0 && turn%s.CheckpointEvery == 0 {
				if err := emit(event{Phase: "checkpoint", Turn: turn}); err != nil {
					return err
				}
				if err := sleep(ctx, checkpointPause); err != nil {
					return err
				}
			}
		}
	}
	return emit(event{Phase: "done"})
}

func newSession(ctx context.Context, base string) (*sdk.Session, error) {
	client, err := openai.NewClient(openai.ClientConfig{Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: strings.TrimRight(base, "/") + "/v1", Credential: credential.Config{Source: credential.None}}}})
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(openai.ModelConfig{Model: "fake"})
	if err != nil {
		return nil, err
	}
	echo := echoTool{
		Spec: tool.Definition{Name: "bench_echo", Description: "Return the benchmark echo payload of exactly `size` bytes tagged with `nonce`.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"size": map[string]any{"type": "integer"}, "nonce": map[string]any{"type": "string"}}, "required": []string{"size", "nonce"}}, OutputSchema: tool.TextSchema()},
		Fn: func(ctx tool.Context, args json.RawMessage) (json.RawMessage, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			var input struct {
				Size  int    `json:"size"`
				Nonce string `json:"nonce"`
			}
			if err := tool.DecodeArguments(args, &input); err != nil {
				return nil, err
			}
			if input.Size < 0 {
				return nil, fmt.Errorf("echo size must be nonnegative")
			}
			return tool.Text(echoPayload(input.Size, input.Nonce)), nil
		},
	}
	return sdk.NewSession(ctx, &sdk.Agent{Tools: []tool.Tool{echo}, Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{})
}

func run(ctx context.Context, base string, s scenario, out io.Writer, sleep pauseFunc) error {
	if err := s.validate(); err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	emit := func(e event) error { return encoder.Encode(e) }
	if err := emit(event{Phase: "runtime"}); err != nil {
		return err
	}
	if err := sleep(ctx, time.Second); err != nil {
		return err
	}
	session, err := newSession(ctx, base)
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	return drive(ctx, s, func(prompt string) error {
		err = session.Start(prompt)
		if err != nil {
			return err
		}
		_, err = session.Wait(ctx)
		return err
	}, emit, sleep)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var s scenario
	err := json.Unmarshal([]byte(os.Getenv("BENCH_SCENARIO")), &s)
	if err == nil {
		base := os.Getenv("BENCH_URL")
		if base == "" {
			err = fmt.Errorf("BENCH_URL is required")
		} else {
			err = run(ctx, base, s, os.Stdout, pause)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "benchagent:", err)
		os.Exit(1)
	}
}

const (
	echoToolName        = "bench_echo"
	echoToolDescription = "Execute a runtime-configured tool contract."
)

type echoTool struct {
	Spec tool.Definition
	Fn   func(tool.Context, json.RawMessage) (json.RawMessage, error)
}

func (t echoTool) Run(ctx tool.Context, args json.RawMessage) (json.RawMessage, error) {
	if t.Fn == nil {
		return nil, fmt.Errorf("tool %q has no implementation", t.Spec.Name)
	}
	return t.Fn(ctx, args)
}

func (t echoTool) ConfigureDefinition(d *tool.Definition) { *d = t.Spec }
