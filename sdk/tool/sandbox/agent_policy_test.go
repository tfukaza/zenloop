package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
)

func TestAgentBridgeUsesPolicyAndHooksWithoutNativeLoading(t *testing.T) {
	for _, restriction := range []string{"policy", "selection", "ceiling", "unregistered"} {
		t.Run(restriction, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var lookupCalls, blockedCalls, codeOnlyCalls atomic.Int32
			spec := func(name string) tool.Definition {
				return tool.Definition{Name: name, Description: name + " short summary",
					Parameters:   map[string]any{"type": "object", "properties": map[string]any{"hidden_input_marker": map[string]any{"type": "string"}}, "additionalProperties": false},
					OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"hidden_output_marker": map[string]any{"type": "string"}}, "required": []string{"hidden_output_marker"}}}
			}
			var lookup tool.Tool = tooltest.Fixture{Spec: spec("lookup"), Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
				lookupCalls.Add(1)
				if strings.Contains(string(args), "timeout") {
					<-c.Done()
					return nil, c.Err()
				}
				if strings.Contains(string(args), "badoutput") {
					return json.RawMessage(`{"hidden_output_marker":123}`), nil
				}
				if c.CallID == "" || c.Agent == nil {
					return nil, fmt.Errorf("missing child identity")
				}
				return json.RawMessage(`{"hidden_output_marker":"lookup"}`), nil
			}}
			lookup, err := tool.WithExecution(lookup, tool.ExecutionOptions{Timeout: 50 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}

			blocked := tooltest.Fixture{Spec: spec("blocked"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				blockedCalls.Add(1)
				return json.RawMessage(`{"hidden_output_marker":"blocked"}`), nil
			}}
			codeOnly := tooltest.Fixture{Spec: spec("code_only"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				codeOnlyCalls.Add(1)
				return json.RawMessage(`{"hidden_output_marker":"code_only"}`), nil
			}}
			backend := backendFunc(func(context.Context, string) (Process, error) {
				return newPipeProcess(t, func(input io.ReadCloser, output io.Writer) error {
					start, err := wire.Read(input)
					if err != nil {
						return err
					}
					wantCatalogSize := 2
					if restriction == "unregistered" {
						wantCatalogSize = 1
					}
					if len(start.Catalog) != wantCatalogSize || start.Catalog[0].Name() != "lookup" || (wantCatalogSize == 2 && start.Catalog[1].Name() != "code_only") {
						return fmt.Errorf("wrong permitted catalog: %+v", start.Catalog)
					}
					if !strings.Contains(start.Catalog[0].Parameters().String(), "hidden_input_marker") {
						return fmt.Errorf("runtime lookup schema missing")
					}
					writer := &wire.Writer{W: output}
					calls := []struct {
						name, args string
						rejected   bool
					}{
						{"blocked", `{}`, true},
						{"lookup", `{"hidden_input_marker":123}`, true},
						{"lookup", `{"hidden_input_marker":"reject"}`, true},
						{"lookup", `{"hidden_input_marker":"badoutput"}`, true},
						{"lookup", `{"hidden_input_marker":"timeout"}`, true},
						{"lookup", `{}`, false},
						{"code_only", `{}`, restriction == "unregistered"},
					}
					for i, call := range calls {
						if err := writer.Write(wire.Frame{Type: "call", ID: uint64(i + 1), Name: call.name, Arguments: json.RawMessage(call.args)}); err != nil {
							return err
						}
						result, err := wire.Read(input)
						if err != nil {
							return err
						}
						if (result.Error != nil) != call.rejected {
							return fmt.Errorf("call %v rejected=%v: %+v", call.name, call.rejected, result)
						}
						if !call.rejected && !strings.Contains(string(result.Data), call.name) {
							return fmt.Errorf("wrong nested result %v", result.Data)
						}
					}
					return writer.Write(wire.Frame{Type: "exit", Output: &builtin.ShellOutput{Stdout: "bridge passed"}})
				}), nil
			})
			executor, err := New(Config{Backend: backend, Tools: []tool.Tool{lookup, blocked, codeOnly}})
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			before, after := map[string]int{}, map[string]int{}
			taskID, identityError := "", ""
			agent := &sdk.Agent{DeferredTools: []tool.Tool{lookup, blocked}, Tools: []tool.Tool{executor.CodeTool()},
				Callbacks: sdk.AgentCallbacks{
					BeforeTool: []sdk.BeforeToolCallback{func(c sdk.ToolCallContext) error {
						mu.Lock()
						defer mu.Unlock()
						before[c.ToolName]++
						if c.TaskID == "" || c.CallID == "" {
							identityError = "missing callback identity"
						}
						if taskID == "" {
							taskID = c.TaskID
						} else if taskID != c.TaskID {
							identityError = "child task identity changed"
						}
						if c.ToolName == "lookup" && strings.Contains(string(c.Arguments), "reject") {
							return fmt.Errorf("hook rejected fixture")
						}
						return nil
					}},
					AfterTool: []sdk.AfterToolCallback{func(c sdk.ToolResultContext) {
						mu.Lock()
						defer mu.Unlock()
						after[c.ToolName]++
						wantRejected := c.ToolName == "lookup" && strings.Contains(string(c.Arguments), "reject")
						wantBadOutput := c.ToolName == "lookup" && strings.Contains(string(c.Arguments), "badoutput")
						wantTimeout := c.ToolName == "lookup" && strings.Contains(string(c.Arguments), "timeout")
						if wantTimeout && !errors.Is(c.Err, context.DeadlineExceeded) {
							identityError = "nested deadline not propagated"
						}
						if c.Invoked == wantRejected || (c.Err != nil) != (wantRejected || wantBadOutput || wantTimeout) {
							identityError = "incorrect callback invocation/error state"
						}
					}},
				}}
			config := sdk.SessionConfig{WorkingDir: t.TempDir()}
			switch restriction {
			case "policy":
				agent.Policy.Tools.Deny = []string{"blocked"}
			case "unregistered":
				agent.Policy.Tools.Deny = []string{"blocked", "code_only"}
			case "selection":
				agent.Capabilities.Tools = map[string]bool{"blocked": false}
			case "ceiling":
				config.Policy.Tools.Deny = []string{"blocked"}
			}
			step := 0
			fake := scriptedModel(func(_ context.Context, r model.Request) (model.Response, error) {
				step++
				if strings.Contains(r.SystemPrompt(), "hidden_input_marker") || strings.Contains(r.SystemPrompt(), "hidden_output_marker") {
					return model.Response{}, fmt.Errorf("hidden bridge schemas leaked into prompt")
				}
				for _, d := range r.Tools().All() {
					if d.Name() == "lookup" || d.Name() == "blocked" || d.Name() == "code_only" {
						return model.Response{}, fmt.Errorf("code tools loaded natively")
					}
					if strings.Contains(d.Description(), "hidden_input_marker") || strings.Contains(d.Description(), `"output_schema"`) || strings.Contains(d.Description(), `"name":"blocked"`) {
						return model.Response{}, fmt.Errorf("bridge metadata leaked schema or forbidden tool")
					}
				}
				if step == 1 {
					return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "code", Name: "execute_code", Arguments: json.RawMessage(`{"code":"controlled script"}`)})}})}, nil
				}
				if step != 2 || r.Messages().Len() != 3 {
					return model.Response{}, fmt.Errorf("unexpected request")
				}
				result := r.Messages().At(2).ToolResults().At(0)
				var out builtin.ShellOutput
				if result.HasError() || result.Data().Decode(&out) != nil || out.Stdout != "bridge passed" {
					return model.Response{}, fmt.Errorf("incorrect bridge result: %+v", result)
				}
				return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
			})
			agent.Parameters = agentctx.AgentParameters{Model: fake, MaxConcurrentTools: 1}
			session, err := sdk.NewSession(ctx, agent, config)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close(context.WithoutCancel(ctx))
			if err := session.Start("use code tools"); err != nil {
				t.Fatal(err)
			}
			result, err := session.Wait(ctx)
			if err != nil || result.Text != "done" {
				t.Fatalf("%+v %v", result, err)
			}
			wantCodeOnly := int32(1)
			if restriction == "unregistered" {
				wantCodeOnly = 0
			}
			if lookupCalls.Load() != 3 || codeOnlyCalls.Load() != wantCodeOnly || blockedCalls.Load() != 0 {
				t.Fatalf("invocations lookup=%d code_only=%d blocked=%d", lookupCalls.Load(), codeOnlyCalls.Load(), blockedCalls.Load())
			}
			mu.Lock()
			defer mu.Unlock()
			for _, name := range []string{"execute_code", "lookup", "code_only"} {
				want := 1
				if name == "code_only" && restriction == "unregistered" {
					want = 0
				}
				if name == "lookup" {
					want = 4
				}
				if before[name] != want || after[name] != want {
					t.Fatalf("hooks %v before=%d after=%d", name, before[name], after[name])
				}
			}
			if before["blocked"] != 0 || before["lookup"] != 4 || identityError != "" {
				t.Fatalf("invalid hook state: %v %v %v", before, after, identityError)
			}
		})
	}
}
