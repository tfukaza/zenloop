// Command agent demonstrates an SDK agent whose file and shell tools run remotely.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/examples/toolworker/internal/identity"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/toolworker"
)

func run() (err error) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 90*time.Second)
	defer timeout()
	tlsConfig, err := identity.Client("/run/secrets")
	if err != nil {
		return err
	}
	endpoint := os.Getenv("TOOL_WORKER_ENDPOINT")
	if endpoint == "" {
		endpoint = "tool-worker:8443"
	}
	startup, stop := context.WithTimeout(ctx, 20*time.Second)
	worker, err := toolworker.Dial(startup, toolworker.ClientConfig{Endpoint: endpoint, TLS: tlsConfig, Tools: []tool.Tool{filetools.ReadFile{}, filetools.WriteFile{}, shell.Shell{}}})
	stop()
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer done()
		if closeErr := worker.Close(cleanup); err == nil {
			err = closeErr
		}
	}()
	token := os.Getenv("TOOL_WORKER_DEMO_TOKEN")
	if token == "" {
		token = "compose-demo"
	}
	scripted := &demoModel{token: token}
	root := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: scripted, MaxModelCalls: 4}, Tools: worker.Tools()}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer done()
		if closeErr := session.Close(cleanup); err == nil {
			err = closeErr
		}
	}()
	if err := session.Start("Verify the remote workspace and application credential boundary."); err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]string{"status": "ok", "token": token, "answer": result.Text})
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// demoModel validates each response before issuing the next tool call.
type demoModel struct {
	token string
	step  int
}

func (*demoModel) ModelID() string { return "scripted-worker-demo" }
func (m *demoModel) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	if err := ctx.Err(); err != nil {
		return model.Response{}, err
	}
	if req.Messages().Len() == 0 || req.Tools().Len() != 3 {
		return model.Response{}, fmt.Errorf("unexpected model request")
	}
	last := req.Messages().At(req.Messages().Len() - 1)
	if m.step == 0 {
		if last.Role() != model.User {
			return model.Response{}, fmt.Errorf("expected initial user instruction")
		}
	} else {
		if last.Role() != model.Tool || last.ToolResults().Len() != 1 {
			return model.Response{}, fmt.Errorf("expected one tool result at step %d", m.step)
		}
		result := last.ToolResults().At(0)
		if result.HasError() {
			return model.Response{}, fmt.Errorf("remote tool failed: %s", result.Error().Message)
		}
		switch m.step {
		case 1:
			var out filetools.WriteFileOutput
			if err := result.Data().Decode(&out); err != nil {
				return model.Response{}, err
			}
			if result.Name() != "write" || out.BytesWritten != len(m.token)+1 {
				return model.Response{}, fmt.Errorf("unexpected write result")
			}
		case 2:
			var out shell.ShellOutput
			if err := result.Data().Decode(&out); err != nil {
				return model.Response{}, err
			}
			if result.Name() != "bash" || out.ExitCode != 0 || out.Stdout != "worker-boundary-ok\n" || out.Stderr != "" || out.StdoutTruncated || out.StderrTruncated {
				return model.Response{}, fmt.Errorf("worker boundary probe failed")
			}
		case 3:
			var out filetools.ReadFileOutput
			if err := result.Data().Decode(&out); err != nil {
				return model.Response{}, err
			}
			if result.Name() != "read" || out.Text != "1: "+m.token+"\n2: shell-ok\n" || out.Truncated {
				return model.Response{}, fmt.Errorf("unexpected remote file contents")
			}
		default:
			return model.Response{}, fmt.Errorf("unexpected extra model request")
		}
	}
	var name string
	var args any
	switch m.step {
	case 0:
		name = "write"
		args = map[string]string{"path": "report.txt", "content": m.token + "\n"}
	case 1:
		name = "bash"
		args = map[string]string{"command": `set -eu; test "$(cat worker-marker.txt)" = worker-only; test -z "${ZENLOOP_APP_SECRET+x}"; test ! -e /run/secrets/app-key.pem; test ! -S /var/run/docker.sock; printf 'shell-ok\n' >> report.txt; printf 'worker-boundary-ok\n'`}
	case 2:
		name = "read"
		args = map[string]string{"path": "report.txt"}
	case 3:
		m.step++
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "Verified remote file, shell execution, and application credential separation."}), StopReason: model.Complete}, nil
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return model.Response{}, err
	}
	m.step++
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: fmt.Sprintf("demo-%d", m.step), Name: name, Arguments: raw})}}), StopReason: model.ToolCalls}, nil
}
