// Command team runs one Code agent connected to a remote Broker team.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/code/brokerclient"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	messagingtools "github.com/tfukaza/zenloop/sdk/messaging/tools"
	"github.com/tfukaza/zenloop/sdk/model"
)

const requestBody = "Review stock.go and stock_test.go. Reply with WORKER FINDINGS and explain Available(2, 5)."
const findings = "WORKER FINDINGS: stock.go clamps negative availability to zero; stock_test.go covers reservations exceeding stock. Available(2, 5) = 0."
const report = "FINAL REPORT\nStock reports inventory available for sale (README.md). stock.go subtracts reserved inventory and clamps at zero: Available(7, 2) = 5. The worker reviewed stock_test.go and confirmed Available(2, 5) = 0, covering reservations exceeding stock."

func main() {
	role := flag.String("role", "", "lead or worker")
	endpoint := flag.String("broker", "https://broker:8443", "Broker HTTPS origin")
	fixture := flag.Bool("fixture", false, "use a deterministic model; no inference")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	if err := run(ctx, *role, *endpoint, *fixture); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, role, endpoint string, fixture bool) (err error) {
	if role != "lead" && role != "worker" {
		return errors.New("role must be lead or worker")
	}
	cert, err := tls.LoadX509KeyPair("/run/broker/client.crt", "/run/broker/client.key")
	if err != nil {
		return err
	}
	pem, err := os.ReadFile("/run/broker/ca.pem")
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return errors.New("invalid Broker CA")
	}
	broker, err := brokerclient.New(ctx, brokerclient.Config{Endpoint: endpoint, Namespace: "deployment-demo", TLSConfig: &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeOwned(broker)) }()
	cfg, err := codeyaml.LoadSession(ctx, codeyaml.SessionConfig{WorkingDir: "/workspace", TranscriptDir: "/artifacts/transcripts", Messaging: broker})
	if err != nil {
		return err
	}
	cfg.Root.Name = role
	cfg.Root.Tools = append(cfg.Root.Tools, messagingtools.Publish{})
	scripted := &scriptedModel{role: role}
	if fixture {
		cfg.Root.Parameters.Model = scripted
	}
	cfg.Root.Callbacks.SystemPrompt = func(sdk.PromptContext) (string, error) {
		if role == "worker" {
			return fmt.Sprintf("You are the worker. When the lead asks for review, read stock.go and stock_test.go, then use publish with channel_id %s with findings beginning WORKER FINDINGS. Include Available(2, 5) = 0 and test coverage. After a successful publication end the task.", scripted.queue), nil
		}
		return "You are the lead. Delegate implementation/test review, then combine returned findings with README.md into FINAL REPORT.", nil
	}
	completed := make(chan sdk.TaskResultContext, 4)
	cfg.Root.Callbacks.AfterTask = []sdk.AfterTaskCallback{func(c sdk.TaskResultContext) {
		select {
		case completed <- c:
		case <-ctx.Done():
		}
	}}
	session, err := sdk.NewSession(ctx, cfg.Root, cfg.Config)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeOwned(session)) }()
	var queue messaging.QueueID
	if role == "worker" {
		queue, err = session.CreateChannel(ctx, "deployment-team", messaging.ChannelOptions{})
	} else {
		queue, err = session.Subscribe(ctx, "deployment-team", messaging.ChannelOptions{})
	}
	if err != nil {
		return err
	}
	scripted.queue = string(queue)
	// The host waits for this readiness artifact before launching the lead.
	if err := writeJSON("/artifacts/ready.json", map[string]any{"agent": session.ID(), "queue": queue, "role": role}); err != nil {
		return err
	}
	if role == "lead" {
		if err := session.WaitIdle(ctx); err != nil {
			return err
		}
		err = session.Start(fmt.Sprintf("Read README.md. Use publish with channel_id %s with body %q. End this task saying Awaiting worker. When WORKER FINDINGS arrives, use it to write FINAL REPORT citing README.md, stock.go and stock_test.go, with Available(7, 2) = 5 and Available(2, 5) = 0. Do not publish the final report.", queue, requestBody))
		if err != nil {
			return err
		}
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case outcome := <-completed:
			if outcome.Err != nil {
				return outcome.Err
			}
			if role == "worker" || strings.Contains(outcome.Result.Text, "FINAL REPORT") {
				return writeJSON("/artifacts/result.json", outcome.Result)
			}
		}
	}
}

func closeOwned(owner interface{ Close(context.Context) error }) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return owner.Close(ctx)
}
func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0600)
}

// scriptedModel validates real tool feedback and delivered model input.
type scriptedModel struct {
	mu          sync.Mutex
	role, queue string
	step        int
}

func (*scriptedModel) ModelID() string { return "deployment-team-fixture" }
func (s *scriptedModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	step := s.step
	s.step++
	if s.role == "worker" && step == 0 {
		if !hasText(r, requestBody) || !hasText(r, "lead-") {
			return model.Response{}, errors.New("worker input missing delivered request/sender")
		}
		return call("inspect-stock", "read", map[string]any{"path": "stock.go"})
	}
	if s.role == "worker" && step == 1 {
		if _, err := toolResult(r, "read", "func Available"); err != nil {
			return model.Response{}, err
		}
		return call("inspect-tests", "read", map[string]any{"path": "stock_test.go"})
	}
	if s.role == "worker" && step == 2 {
		if _, err := toolResult(r, "read", "TestAvailable"); err != nil {
			return model.Response{}, err
		}
		return call("reply", "publish", map[string]any{"channel_id": s.queue, "body": findings})
	}
	if s.role == "worker" && step == 3 {
		if err := receipt(r, "reply"); err != nil {
			return model.Response{}, err
		}
		return completion("Findings published."), nil
	}
	if s.role == "lead" && step == 0 {
		return call("inspect-readme", "read", map[string]any{"path": "README.md"})
	}
	if s.role == "lead" && step == 1 {
		if _, err := toolResult(r, "read", "Stock"); err != nil {
			return model.Response{}, err
		}
		return call("request", "publish", map[string]any{"channel_id": s.queue, "body": requestBody})
	}
	if s.role == "lead" && step == 2 {
		if err := receipt(r, "request"); err != nil {
			return model.Response{}, err
		}
		return completion("Awaiting worker."), nil
	}
	if s.role == "lead" && step == 3 {
		if !hasText(r, findings) || !hasText(r, "worker-") {
			return model.Response{}, errors.New("lead input missing worker findings/sender")
		}
		return completion(report), nil
	}
	return model.Response{}, errors.New("unexpected model request")
}
func hasText(r model.Request, text string) bool {
	for _, m := range r.Messages().All() {
		if m.Role() == model.User && strings.Contains(m.Text(), text) {
			return true
		}
	}
	return false
}
func call(id, name string, args any) (model.Response, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return model.Response{}, err
	}
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: raw})}}), StopReason: model.ToolCalls}, nil
}
func completion(text string) model.Response {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: text}), StopReason: model.Complete}
}
func toolResult(r model.Request, id, contains string) (json.RawMessage, error) {
	messages := r.Messages()
	index := messages.Len() - 1
	for index >= 0 && messages.At(index).Role() == model.Developer {
		index--
	}
	if index < 1 || messages.At(index).ToolResults().Len() != 1 {
		return nil, errors.New("missing tool feedback")
	}
	v := messages.At(index).ToolResults().At(0)
	previous := messages.At(index - 1)
	if previous.ToolCalls().Len() != 1 || v.CallID() != previous.ToolCalls().At(0).ID() || v.Name() != id || v.HasError() {
		return nil, fmt.Errorf("tool feedback failed for %s", id)
	}
	raw := json.RawMessage(v.Data().String())
	if !strings.Contains(string(raw), contains) {
		return nil, fmt.Errorf("tool feedback lacks %s", contains)
	}
	return raw, nil
}
func receipt(r model.Request, id string) error {
	raw, err := toolResult(r, "publish", "message_id")
	if err != nil {
		return err
	}
	var result struct {
		Recipients int    `json:"recipients"`
		MessageID  string `json:"message_id"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Recipients != 1 || result.MessageID == "" {
		return errors.New("invalid Broker publish receipt")
	}
	return nil
}
