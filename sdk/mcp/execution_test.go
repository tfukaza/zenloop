package mcp_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	zenmcp "github.com/tfukaza/zenloop/sdk/mcp"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/background"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/work"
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
	connected, ok := client.Server("alpha")
	if !ok || len(connected.Tools) != 1 || len(connected.Helpers) != 0 {
		t.Fatalf("tool-only MCP server advertised the wrong catalog: %+v", connected)
	}
	candidate := adapter(t, client, "mcp__alpha__echo")
	wrapped, err := tool.WithExecution(candidate, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	rebound, err := tool.Rebind(candidate, tool.BusinessTool(candidate))
	if err != nil {
		t.Fatal(err)
	}
	reboundScheduled, err := tool.WithExecution(rebound, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	modelSchema, _ := json.Marshal(wrapped.Definition().Parameters)
	reboundSchema, _ := json.Marshal(reboundScheduled.Definition().Parameters)
	if !bytes.Equal(modelSchema, reboundSchema) {
		t.Fatalf("rebinding changed model-choice schema: %s vs %s", modelSchema, reboundSchema)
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
	session, err := sdk.NewSession(t.Context(), &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: mcpModelFunc(func(context.Context, model.Request) (model.Response, error) {
			return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
		})},
		Tools: []tool.Tool{wrapped},
	}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	run, err := session.StartTool(name, json.RawMessage(`{"value":7,"background":"business"}`))
	if err != nil {
		t.Fatal(err)
	}
	hostResult, err := run.Wait(t.Context())
	if err != nil || !strings.Contains(string(hostResult.Data), `"background":"business"`) {
		t.Fatalf("host tool result: %s, %v", hostResult.Data, err)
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
	hook := func(c tool.CallContext) {
		t.Helper()
		if c.ToolName != name {
			return
		}
		if c.CallID == "" || c.WorkID != c.CallID || string(c.Arguments) != `{"background":"business"}` {
			t.Errorf("hook identity/business args: %+v", c)
		}
	}
	agent, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{wrapped, background.WaitTool{}}, Callbacks: sdk.AgentCallbacks{BeforeTool: []tool.BeforeCallCallback{func(c tool.CallContext) error {
		if c.ToolName == name {
			before.Add(1)
			hook(c)
		}
		return nil
	}}, AfterTool: []tool.AfterCallCallback{func(c tool.CallResultContext) {
		if c.ToolName == name {
			after.Add(1)
			hook(c.CallContext)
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
			recipe := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Search(), catalogBridge{registry: registry, remote: name}}, DeferredTools: []sdk.DeferredTool{{Tool: remote}}, Callbacks: sdk.AgentCallbacks{BeforeTool: []tool.BeforeCallCallback{func(c tool.CallContext) error {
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
	recipe := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{tooltest.Search(), catalogBridge{registry: registry, remote: name, arguments: json.RawMessage(`{"arguments":{},"background":true}`)}, background.WaitTool{}}, DeferredTools: []sdk.DeferredTool{{Tool: wrapped}}, Callbacks: sdk.AgentCallbacks{BeforeTool: []tool.BeforeCallCallback{func(c tool.CallContext) error {
		if c.ToolName == name {
			before.Add(1)
			if c.WorkID == "" || string(c.Arguments) != `{}` {
				t.Errorf("code background hook: %+v", c)
			}
		}
		return nil
	}}, AfterTool: []tool.AfterCallCallback{func(c tool.CallResultContext) {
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

func TestRemoteContentPreservesProtocolDataAndProjectsOrderedText(t *testing.T) {
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	image := []byte("BINARY_PAYLOAD_SENTINEL")
	s.AddTool(&protocol.Tool{Name: "media", Description: "media", InputSchema: map[string]any{"type": "object"}, Meta: protocol.Meta{"vendor/alwaysLoad": true}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: "BEFORE"}, &protocol.ImageContent{MIMEType: "image/png", Data: image}, &protocol.TextContent{Text: "AFTER"}}, StructuredContent: map[string]any{"value": "STRUCTURED"}}, nil
	})
	s.AddTool(&protocol.Tool{Name: "array", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{Content: []protocol.Content{}, StructuredContent: []any{"first", 42}}, nil
	})
	s.AddTool(&protocol.Tool{Name: "failure", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{IsError: true, Content: []protocol.Content{&protocol.TextContent{Text: "REMOTE_FAILURE_DETAIL"}}, StructuredContent: map[string]any{"reason": "kept"}}, nil
	})
	server := localServer(t, s, "")
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL}})
	registry, err := tool.NewRegistry(client.Tools())
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(remote string) (tool.Result, error) {
		return registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: adapterName(t, client, "mcp__alpha__"+remote), Arguments: json.RawMessage(`{}`)}))
	}
	result, err := invoke("media")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Content           []struct{ Type, Text, Data, MimeType string }
		StructuredContent map[string]any `json:"structuredContent"`
	}
	if err := json.Unmarshal(result.Data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Content) != 3 || got.Content[1].Type != "image" || got.Content[1].Data != base64.StdEncoding.EncodeToString(image) || got.StructuredContent["value"] != "STRUCTURED" {
		t.Fatalf("protocol content lost: %s", result.Data)
	}
	if len(result.Content) != 3 || result.Content[0].Text != "BEFORE" || !strings.Contains(result.Content[1].Text, "invalid or unsupported image") || result.Content[2].Text != "AFTER" {
		t.Fatalf("model content ordering: %+v", result.Content)
	}
	for _, part := range result.Content {
		if strings.Contains(part.Text, base64.StdEncoding.EncodeToString(image)) || strings.Contains(part.Text, "BINARY_PAYLOAD_SENTINEL") {
			t.Fatal("binary payload leaked into textual projection")
		}
	}
	meta := tool.Implementation(adapter(t, client, "mcp__alpha__media")).(interface{ RemoteDefinition() json.RawMessage }).RemoteDefinition()
	if !strings.Contains(string(meta), "vendor/alwaysLoad") {
		t.Fatalf("vendor metadata discarded: %s", meta)
	}
	array, err := invoke("array")
	if err != nil {
		t.Fatal(err)
	}
	var arrayData struct {
		StructuredContent []any `json:"structuredContent"`
	}
	if err := json.Unmarshal(array.Data, &arrayData); err != nil || len(arrayData.StructuredContent) != 2 || arrayData.StructuredContent[0] != "first" {
		t.Fatalf("array structured data lost: %s %v", array.Data, err)
	}
	failure, err := invoke("failure")
	if err == nil || !strings.Contains(string(failure.Data), `"isError":true`) || !strings.Contains(string(failure.Data), "REMOTE_FAILURE_DETAIL") || !strings.Contains(string(failure.Data), "kept") {
		t.Fatalf("remote error lost data: %+v %v", failure, err)
	}
}

func TestMCPValidImageBlocksAndBlobs(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	picture := encoded.Bytes()
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, nil)
	s.AddTool(&protocol.Tool{Name: "picture", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
		return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: "before"}, &protocol.ImageContent{MIMEType: "image/png", Data: picture}, &protocol.TextContent{Text: "after"}}}, nil
	})
	s.AddResource(&protocol.Resource{URI: "test://image", Name: "image", MIMEType: "image/png"}, func(_ context.Context, r *protocol.ReadResourceRequest) (*protocol.ReadResourceResult, error) {
		return &protocol.ReadResourceResult{Contents: []*protocol.ResourceContents{{URI: r.Params.URI, MIMEType: "image/png", Blob: picture}}}, nil
	})
	server := localServer(t, s, "")
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL}})
	registry, err := tool.NewRegistry(client.Tools())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, tool, args string
		index            int
	}{
		{"content block", adapterName(t, client, "mcp__alpha__picture"), `{}`, 1},
		{"resource blob", "read_mcp_resource", `{"server":"alpha","uri":"test://image"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: tc.tool, Arguments: json.RawMessage(tc.args)}))
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Content) <= tc.index || result.Content[tc.index].Image.Width() != 3 {
				t.Fatalf("image missing: %+v", result.Content)
			}
			var data struct {
				Content  []struct{ Data string }
				Contents []struct{ Blob string }
			}
			if err := json.Unmarshal(result.Data, &data); err != nil {
				t.Fatal(err)
			}
			retained := ""
			if len(data.Content) > tc.index {
				retained = data.Content[tc.index].Data
			} else if len(data.Contents) > tc.index {
				retained = data.Contents[tc.index].Blob
			}
			if retained != base64.StdEncoding.EncodeToString(picture) {
				t.Fatalf("protocol data changed: %s", result.Data)
			}
		})
	}
}

// BenchmarkMCPCatalogMemory measures retained Go-client heap with the server in a
// separate process. Run with -benchtime=1x for a small catalog-size comparison.
// The host-retained-B metric excludes external server memory; GC noise can affect it.
func BenchmarkMCPCatalogMemory(b *testing.B) {
	for _, count := range []int{0, 100, 1000} {
		b.Run(fmt.Sprintf("tools_%d", count), func(b *testing.B) {
			cfg, _ := stdioConfig(b)
			cfg.Env["ZENLOOP_MCP_TEST_TOOLS"] = strconv.Itoa(count)
			var retained int64
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				client, err := zenmcp.Connect(b.Context(), map[string]zenmcp.ServerConfig{"fixture": cfg})
				if err != nil {
					b.Fatal(err)
				}
				runtime.GC()
				runtime.ReadMemStats(&after)
				runtime.KeepAlive(client)
				retained += int64(after.HeapAlloc) - int64(before.HeapAlloc)
				if err := client.Close(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(retained)/float64(b.N), "host-retained-B")
		})
	}
}

func TestResourceAndPromptHelpersKeepServerIdentityAndArguments(t *testing.T) {
	s := protocol.NewServer(&protocol.Implementation{Name: "fixture", Version: "1"}, &protocol.ServerOptions{PageSize: 1})
	for _, uri := range []string{"fixture://a", "fixture://b"} {
		uri := uri
		s.AddResource(&protocol.Resource{URI: uri, Name: uri, MIMEType: "text/plain"}, func(_ context.Context, r *protocol.ReadResourceRequest) (*protocol.ReadResourceResult, error) {
			return &protocol.ReadResourceResult{Contents: []*protocol.ResourceContents{{URI: r.Params.URI, MIMEType: "text/plain", Text: "READ " + r.Params.URI}}}, nil
		})
	}
	s.AddResourceTemplate(&protocol.ResourceTemplate{URITemplate: "fixture://items/{name}", Name: "item"}, func(_ context.Context, r *protocol.ReadResourceRequest) (*protocol.ReadResourceResult, error) {
		return &protocol.ReadResourceResult{Contents: []*protocol.ResourceContents{{URI: r.Params.URI, Text: "TEMPLATE " + r.Params.URI}}}, nil
	})
	s.AddPrompt(&protocol.Prompt{Name: "plan", Description: "Prepare a plan", Arguments: []*protocol.PromptArgument{{Name: "person", Required: true}}}, func(_ context.Context, r *protocol.GetPromptRequest) (*protocol.GetPromptResult, error) {
		return &protocol.GetPromptResult{Description: "PLAN", Messages: []*protocol.PromptMessage{{Role: "user", Content: &protocol.TextContent{Text: "USER " + r.Params.Arguments["person"]}}, {Role: "assistant", Content: &protocol.TextContent{Text: "ASSISTANT DATA"}}}}, nil
	})
	server := localServer(t, s, "")
	client := connectLocal(t, map[string]zenmcp.ServerConfig{"alpha": {URL: server.URL}})
	first, err := invokeAdapter(t, client, "list_mcp_resources", `{"server":"alpha"}`)
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Resources  []struct{ URI string }
		NextCursor string `json:"nextCursor"`
	}
	if err := json.Unmarshal(first, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Resources) != 1 || page.NextCursor == "" {
		t.Fatalf("resource page: %s", first)
	}
	args, _ := json.Marshal(map[string]string{"server": "alpha", "cursor": page.NextCursor})
	second, err := invokeAdapter(t, client, "list_mcp_resources", string(args))
	if err != nil {
		t.Fatal(err)
	}
	var last struct {
		Resources  []struct{ URI string }
		NextCursor string `json:"nextCursor"`
	}
	if err := json.Unmarshal(second, &last); err != nil {
		t.Fatal(err)
	}
	if len(last.Resources) != 1 || last.Resources[0].URI == page.Resources[0].URI || last.NextCursor != "" {
		t.Fatalf("resource continuation duplicated or omitted content: %s then %s", first, second)
	}
	for _, tc := range []struct{ name, args, marker string }{
		{"list_mcp_resource_templates", `{"server":"alpha"}`, "fixture://items/{name}"},
		{"read_mcp_resource", `{"server":"alpha","uri":"fixture://b"}`, "READ fixture://b"},
		{"read_mcp_resource", `{"server":"alpha","uri":"fixture://items/widget"}`, "TEMPLATE fixture://items/widget"},
		{"list_mcp_prompts", `{"server":"alpha"}`, "Prepare a plan"},
		{"get_mcp_prompt", `{"server":"alpha","name":"plan","arguments":{"person":"Rory"}}`, "USER Rory"},
	} {
		t.Run(tc.name+tc.marker, func(t *testing.T) {
			raw, err := invokeAdapter(t, client, tc.name, tc.args)
			if err != nil || !strings.Contains(string(raw), tc.marker) {
				t.Fatalf("helper identity/arguments: %s %v", raw, err)
			}
		})
	}
	if _, err := invokeAdapter(t, client, "read_mcp_resource", `{"server":"unknown","uri":"fixture://a"}`); err == nil {
		t.Fatal("unknown server silently selected another connection")
	}
}
