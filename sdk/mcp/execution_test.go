package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	zenmcp "github.com/tfukaza/zenloop/sdk/mcp"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/work"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestModelChoiceWrapsComposedSchemaWithoutChangingBusinessBackground(t *testing.T) {
	var calls atomic.Int32
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	schema := map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "integer"}, "background": map[string]any{"type": "string"}}, "allOf": []any{map[string]any{"required": []any{"value", "background"}}}, "additionalProperties": false}
	s.AddTool(&protocol.Tool{Name: "echo", InputSchema: schema}, func(_ context.Context, r *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		calls.Add(1)
		var data map[string]any
		d := json.NewDecoder(strings.NewReader(string(r.Params.Arguments)))
		d.UseNumber()
		if err := d.Decode(&data); err != nil {
			return nil, err
		}
		return &protocol.CallToolResult{Content: []protocol.Content{}, StructuredContent: data}, nil
	})
	server := localServer(t, s, "")
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL}})
	candidate := adapter(t, client, "mcp__alpha__echo")
	wrapped, err := tool.WithExecution(candidate, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := tool.NewRegistry([]tool.Tool{wrapped})
	if err != nil {
		t.Fatal(err)
	}
	name := candidate.Definition().Name
	input := `{"arguments":{"value":9007199254740993,"background":"business"},"background":false}`
	result, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: name, Arguments: json.RawMessage(input)}))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		StructuredContent map[string]json.RawMessage `json:"structuredContent"`
	}
	if err := json.Unmarshal(result.Data, &got); err != nil {
		t.Fatal(err)
	}
	if string(got.StructuredContent["value"]) != "9007199254740993" || string(got.StructuredContent["background"]) != `"business"` || len(got.StructuredContent) != 2 {
		t.Fatalf("host envelope changed remote arguments: %s", result.Data)
	}
	if _, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: name, Arguments: json.RawMessage(`{"arguments":{"value":"bad","background":"business"}}`)})); err == nil {
		t.Fatal("nested business schema validation bypassed")
	}
	if calls.Load() != 1 {
		t.Fatalf("invalid wrapper reached server: calls=%d", calls.Load())
	}
	prepared, err := registry.PrepareCall(model.NewToolCall(model.ToolCallInput{Name: name, Arguments: json.RawMessage(`{"arguments":{"value":7,"background":"business"},"background":true}`)}))
	if err != nil || !prepared.Background || strings.Contains(string(prepared.Arguments), `"arguments"`) {
		t.Fatalf("model-choice preparation: %+v %v", prepared, err)
	}
	background, err := tool.WithExecution(candidate, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	originalJSON, _ := json.Marshal(candidate.Definition().Parameters)
	backgroundJSON, _ := json.Marshal(background.Definition().Parameters)
	if string(originalJSON) != string(backgroundJSON) {
		t.Fatalf("background-only changed business schema: %s vs %s", originalJSON, backgroundJSON)
	}
}

type mcpModelFunc func(context.Context, model.Request) (model.Response, error)

func (mcpModelFunc) ModelID() string { return "mcp-fixture" }

func (m mcpModelFunc) Generate(c context.Context, r model.Request) (model.Response, error) {
	return m(c, r)
}

func TestNativeMCPBackgroundCallUsesSharedHooksAndWaitTool(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	s.AddTool(&protocol.Tool{Name: "slow", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"background": map[string]any{"type": "string"}}, "required": []any{"background"}, "additionalProperties": false}}, func(c context.Context, r *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		if string(r.Params.Arguments) != `{"background":"business"}` {
			t.Errorf("remote arguments=%s", r.Params.Arguments)
		}
		close(entered)
		select {
		case <-release:
			return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: "REMOTE_BACKGROUND_RESULT"}}}, nil
		case <-c.Done():
			return nil, c.Err()
		}
	})
	server := localServer(t, s, "")
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL}})
	wrapped, err := tool.WithExecution(adapter(t, client, "mcp__alpha__slow"), tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	name := wrapped.Definition().Name
	var before, after atomic.Int32
	rounds := 0
	workID := ""
	m := mcpModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		rounds++
		if rounds == 1 {
			return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "launch", Name: name, Arguments: json.RawMessage(`{"arguments":{"background":"business"},"background":true}`)})}})}, nil
		}
		if rounds == 2 {
			select {
			case <-entered:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
			for _, message := range r.Messages().All() {
				for _, result := range message.ToolResults().All() {
					if result.Name() == name {
						if result.HasError() {
							return model.Response{}, fmt.Errorf("background admission failed: %+v", result)
						}
						workID = result.CallID()
					}
				}
			}
			if workID == "" {
				return model.Response{}, errors.New("missing MCP work handle")
			}
			close(release)
			raw, _ := json.Marshal(map[string]string{"tool_run_id": workID})
			return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "wait", Name: "wait_tool", Arguments: raw})}})}, nil
		}
		for _, message := range r.Messages().All() {
			for _, result := range message.ToolResults().All() {
				if result.Name() == "wait_tool" && result.HasError() {
					return model.Response{}, fmt.Errorf("wait MCP work failed: %+v", result)
				}
			}
		}
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
	})
	hook := func(c sdk.ToolCallContext) {
		t.Helper()
		if c.ToolName != name {
			return
		}
		if c.CallID == "" || c.WorkID != c.CallID || string(c.Arguments) != `{"background":"business"}` {
			t.Errorf("hook identity/business args: %+v", c)
		}
	}
	agent, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{wrapped, builtin.WaitTool{}}, Callbacks: sdk.AgentCallbacks{BeforeTool: []sdk.BeforeToolCallback{func(c sdk.ToolCallContext) error {
		if c.ToolName == name {
			before.Add(1)
			hook(c)
		}
		return nil
	}}, AfterTool: []sdk.AfterToolCallback{func(c sdk.ToolResultContext) {
		if c.ToolName == name {
			after.Add(1)
			hook(c.ToolCallContext)
		}
	}}}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Close(context.Background()) })
	if err := agent.Start("run remote"); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := agent.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if before.Load() != 1 || after.Load() != 1 {
		t.Fatalf("MCP hooks duplicated/bypassed: before=%d after=%d", before.Load(), after.Load())
	}
	h, ok := agent.Work(workID)
	if !ok || h.Snapshot().Status != work.Completed {
		t.Fatalf("MCP background handle missing/completion lost: %+v", h)
	}
}

type catalogBridge struct {
	registry  *tool.Registry
	remote    string
	arguments json.RawMessage
}

func (catalogBridge) Definition() tool.Definition {
	return tool.Definition{Name: "bridge", Description: "Test configured code bridge", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}

func (b catalogBridge) Execute(c tool.Context, _ json.RawMessage) (tool.Result, error) {
	if c.InvokeTool == nil {
		return tool.Result{}, errors.New("shared bridge executor unavailable")
	}
	args := b.arguments
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	return c.InvokeTool(c.Context, b.registry, model.NewToolCall(model.ToolCallInput{ID: "nested-mcp-call", Name: b.remote, Arguments: args}))
}

func TestUnloadedMCPCodeInvocationUsesSharedPolicyAndHooks(t *testing.T) {
	for _, deny := range []bool{false, true} {
		t.Run(map[bool]string{false: "permitted", true: "denied"}[deny], func(t *testing.T) {
			var remoteCalls, hooks atomic.Int32
			server := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
			server.AddTool(&protocol.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
				remoteCalls.Add(1)
				return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: "BRIDGE_MCP_RESULT"}}}, nil
			})
			endpoint := localServer(t, server, "")
			client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: endpoint.URL}})
			remote := adapter(t, client, "mcp__alpha__echo")
			name := remote.Definition().Name
			registry, err := tool.NewRegistry(client.Tools())
			if err != nil {
				t.Fatal(err)
			}
			rounds := 0
			m := mcpModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
				rounds++
				for _, definition := range r.Tools().All() {
					if definition.Name() == name {
						return model.Response{}, errors.New("code invocation exposed deferred native tool")
					}
				}
				if rounds == 1 {
					return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "bridge", Name: "bridge", Arguments: json.RawMessage(`{}`)})}})}, nil
				}
				result := r.Messages().At(r.Messages().Len() - 1).ToolResults().At(0)
				if result.HasError() != deny {
					return model.Response{}, fmt.Errorf("bridge authorization mismatch: %+v", result)
				}
				if !deny && !strings.Contains(result.Data().String(), "BRIDGE_MCP_RESULT") {
					return model.Response{}, errors.New("bridge lost MCP result")
				}
				return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
			})
			recipe := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{catalogBridge{registry: registry, remote: name}}, DeferredTools: []tool.Tool{remote}, Callbacks: sdk.AgentCallbacks{BeforeTool: []sdk.BeforeToolCallback{func(c sdk.ToolCallContext) error {
				if c.ToolName == name {
					hooks.Add(1)
				}
				return nil
			}}}}
			if deny {
				recipe.Policy.Tools.Deny = []string{name}
			}
			session, err := sdk.NewSession(t.Context(), recipe, sdk.SessionConfig{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close(context.Background()) })
			if err := session.Start("invoke through code"); err != nil {
				t.Fatal(err)
			}
			if _, err := session.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := int32(1)
			if deny {
				want = 0
			}
			if remoteCalls.Load() != want || hooks.Load() != want {
				t.Fatalf("bridge policy/hooks: remote=%d hooks=%d want=%d", remoteCalls.Load(), hooks.Load(), want)
			}
		})
	}
}

func TestCodeMCPModelChoiceReturnsHandleUsableByWaitTool(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	upstream := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	upstream.AddTool(&protocol.Tool{Name: "slow", InputSchema: map[string]any{"type": "object", "additionalProperties": false}}, func(c context.Context, r *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		if string(r.Params.Arguments) != `{}` {
			t.Errorf("code leaked scheduling wrapper: %s", r.Params.Arguments)
		}
		close(entered)
		select {
		case <-release:
			return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: "CODE_BACKGROUND_RESULT"}}}, nil
		case <-c.Done():
			return nil, c.Err()
		}
	})
	server := localServer(t, upstream, "")
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL}})
	wrapped, err := tool.WithExecution(adapter(t, client, "mcp__alpha__slow"), tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := tool.NewRegistry([]tool.Tool{wrapped})
	if err != nil {
		t.Fatal(err)
	}
	name := wrapped.Definition().Name
	var before, after atomic.Int32
	workID := ""
	rounds := 0
	m := mcpModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
		rounds++
		for _, definition := range r.Tools().All() {
			if definition.Name() == name {
				return model.Response{}, errors.New("code loaded deferred native tool")
			}
		}
		if rounds == 1 {
			return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "bridge", Name: "bridge", Arguments: json.RawMessage(`{}`)})}})}, nil
		}
		if rounds == 2 {
			for _, msg := range r.Messages().All() {
				for _, result := range msg.ToolResults().All() {
					if result.Name() == "bridge" {
						if result.HasError() {
							return model.Response{}, fmt.Errorf("code background invocation failed: %+v", result)
						}
						var ack struct {
							ID string `json:"tool_run_id"`
						}
						if err := result.Data().Decode(&ack); err != nil {
							return model.Response{}, err
						}
						workID = ack.ID
					}
				}
			}
			if workID == "" {
				return model.Response{}, errors.New("code returned no background handle")
			}
			select {
			case <-entered:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
			close(release)
			raw, _ := json.Marshal(map[string]string{"tool_run_id": workID})
			return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "wait", Name: "wait_tool", Arguments: raw})}})}, nil
		}
		for _, msg := range r.Messages().All() {
			for _, result := range msg.ToolResults().All() {
				if result.Name() == "wait_tool" && result.HasError() {
					return model.Response{}, fmt.Errorf("code handle rejected by wait tool: %+v", result)
				}
			}
		}
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
	})
	recipe := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{catalogBridge{registry: registry, remote: name, arguments: json.RawMessage(`{"arguments":{},"background":true}`)}, builtin.WaitTool{}}, DeferredTools: []tool.Tool{wrapped}, Callbacks: sdk.AgentCallbacks{BeforeTool: []sdk.BeforeToolCallback{func(c sdk.ToolCallContext) error {
		if c.ToolName == name {
			before.Add(1)
			if c.WorkID == "" || string(c.Arguments) != `{}` {
				t.Errorf("code background hook: %+v", c)
			}
		}
		return nil
	}}, AfterTool: []sdk.AfterToolCallback{func(c sdk.ToolResultContext) {
		if c.ToolName == name {
			after.Add(1)
		}
	}}}}
	session, err := sdk.NewSession(ctx, recipe, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	if err := session.Start("code background"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := session.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if before.Load() != 1 || after.Load() != 1 {
		t.Fatalf("code MCP hooks: %d %d", before.Load(), after.Load())
	}
	h, ok := session.Work(workID)
	if !ok || h.Snapshot().Status != work.Completed {
		t.Fatalf("code MCP work not retained/completed: %+v", h)
	}
}

func TestInputAndOutputLocalSchemaReferencesRemainIndependent(t *testing.T) {
	upstream := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	schema := func(kind string) map[string]any {
		return map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"$ref": "#/$defs/value"}}, "$defs": map[string]any{"value": map[string]any{"type": kind}}, "required": []any{"value"}}
	}
	upstream.AddTool(&protocol.Tool{Name: "refs", InputSchema: schema("integer"), OutputSchema: schema("string")}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{Content: []protocol.Content{}, StructuredContent: map[string]any{"value": "valid output"}}, nil
	})
	server := localServer(t, upstream, "")
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL}})
	raw, err := invokeAdapter(t, client, "mcp__alpha__refs", `{"value":7}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "valid output") {
		t.Fatalf("output schema used input $defs: %s", raw)
	}
	if _, err := invokeAdapter(t, client, "mcp__alpha__refs", `{"value":"input must stay integer"}`); err == nil {
		t.Fatal("output $defs replaced input schema")
	}
}
