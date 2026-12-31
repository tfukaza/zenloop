// Package google adapts the stateless Gemini Interactions API over HTTP.
package google

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/conversation"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

const (
	providerID      = "google"
	officialBaseURL = "https://generativelanguage.googleapis.com"
)

var nativeContent = conversation.PartEncoder{TextType: "text", Image: func(mimeType, data string) map[string]any {
	return map[string]any{"type": "image", "mime_type": mimeType, "data": data}
}}

// ModelConfig selects typed generation settings, separate from connection credentials.
type ModelConfig struct {
	// ThinkingLevel selects the provider-native effort or level. Empty uses the provider default.
	ThinkingLevel string
	// InputContextWindowTokens overrides usable input metadata. Zero discovers
	// official-model limits on demand. Custom routes need an override.
	InputContextWindowTokens int64
	Model                    string
	MaxOutputTokens          int
	Options                  Options
	Discovery                model.ToolDiscoveryMode
}

// Model is safe for concurrent calls and retains no conversation state.
type Model struct {
	discovery     model.ToolDiscoveryMode
	inputWindow   *conversation.InputWindow
	client        wire.HTTP
	name          string
	options       map[string]json.RawMessage
	toolRetrieval string
	direct        bool
}

// SelectModel validates and snapshots typed model settings without I/O.
func (c *Client) SelectModel(config model.Config) (model.Model, error) {
	cfg, ok := config.(ModelConfig)
	if !ok {
		return nil, fmt.Errorf("google: invalid model configuration %T", config)
	}
	return c.bind(cfg)
}

func (c *Client) bind(cfg ModelConfig) (*Model, error) {
	maxTokens, err := conversation.ValidateModelConfig(cfg.InputContextWindowTokens, cfg.Model, cfg.MaxOutputTokens)
	if err != nil {
		return nil, fmt.Errorf("google: %w", err)
	}
	fields, err := cfg.Options.freeze()
	if err != nil {
		return nil, fmt.Errorf("google: %w", err)
	}
	if err := wire.MergeStringOption(fields, cfg.ThinkingLevel, "generation_config", "thinking_level"); err != nil {
		return nil, err
	}
	generation := wire.DecodeObject(fields["generation_config"])
	if generation == nil {
		generation = map[string]json.RawMessage{}
	}
	generation["max_output_tokens"], _ = json.Marshal(maxTokens)
	fields["generation_config"], err = json.Marshal(generation)
	if err != nil {
		return nil, fmt.Errorf("google: %w", err)
	}
	transport := c.transport()
	direct := transport.Connection.Gateway == nil && strings.TrimRight(transport.BaseURL, "/") == officialBaseURL
	supportsDiscovery := direct && cfg.Model == "gemini-4-neon"
	var retrieval string
	switch cfg.Discovery {
	case "":
		if supportsDiscovery {
			retrieval = "server"
		}
	case model.ToolDiscoveryClient:
	case model.ToolDiscoveryHybrid:
		if !supportsDiscovery {
			return nil, fmt.Errorf("google: hybrid tool discovery requires direct gemini-4-neon")
		}
		retrieval = "client"
	case model.ToolDiscoveryProvider:
		if !supportsDiscovery {
			return nil, fmt.Errorf("google: provider tool discovery requires direct gemini-4-neon")
		}
		retrieval = "server"
	default:
		return nil, fmt.Errorf("google: unknown discovery mode %q", cfg.Discovery)
	}
	window := conversation.NewInputWindow(cfg.InputContextWindowTokens, maxTokens, transport.BaseURL, officialBaseURL, transport.Connection.Gateway != nil, cfg.Model, c.ModelInfo)
	return &Model{discovery: cfg.Discovery, inputWindow: window,
		client: transport,
		name:   cfg.Model, options: fields, toolRetrieval: retrieval, direct: direct,
	}, nil
}

// ModelID returns the configured model identifier without performing I/O.
func (m *Model) ModelID() string { return m.name }

// ToolHooks binds Interactions tool retrieval and projection to this model.
func (m *Model) ToolHooks() model.ToolHooks {
	return model.ToolHooks{Discovery: m.discovery,
		HostedDeferredSearch: func() bool { return m.toolRetrieval == "server" },
		ValidateProviderMCP:  m.validateProviderMCP,
		ValidateToolSession:  m.validateToolSession,
		ProjectToolRequest:   m.projectToolRequest,
	}
}

func (m *Model) validateToolSession() (model.ToolSessionBinding, error) {
	return model.ToolSessionBinding{Key: "gemini tool_retrieval", Value: m.toolRetrieval}, nil
}

func (m *Model) projectToolRequest(ctx context.Context, req model.Request) (model.ToolRequestProjection, error) {
	if m.toolRetrieval == "" {
		return model.ToolRequestProjection{Request: req}, nil
	}
	current := make(map[string]model.ToolDefinition, req.ActiveTools().Len())
	for _, definition := range req.ActiveTools().All() {
		current[definition.Name()] = definition
	}
	restart := changedEagerTool(req)
	for _, exposure := range req.ToolExposures().All() {
		old := exposure.Definition
		if !exposure.Baseline && exposure.BeforeMessage > req.ToolReplayStart() &&
			old.WithDeferred(false) != current[old.Name()].WithDeferred(false) {
			restart = true
		}
	}
	visible := make(map[string]model.ToolDefinition)
	for _, exposure := range req.ToolExposures().All() {
		old := exposure.Definition
		now := current[old.Name()]
		if (restart || exposure.Baseline) && now.Deferred() && now.ExposureVersion() == old.ExposureVersion() {
			visible[now.Name()] = now
		}
	}
	projection, err := conversation.ProjectToolPrefix(ctx, req, restart, historicalToolContext)
	if err != nil {
		return model.ToolRequestProjection{}, err
	}
	in := projection.Request.Input()
	var carried []model.ToolDefinition
	in.ActiveTools = make([]model.ToolDefinition, 0, req.ActiveTools().Len())
	for _, definition := range req.ActiveTools().All() {
		if d, ok := visible[definition.Name()]; ok {
			carried = append(carried, d)
			definition = d.WithDeferred(false)
		}
		if m.toolRetrieval != "client" || !definition.Deferred() {
			in.ActiveTools = append(in.ActiveTools, definition)
		}
	}
	in.Tools, in.ActiveTools, in.ToolUpdates = in.ActiveTools, nil, nil
	projection.Request = model.NewRequest(in)
	projection.CarriedTools = model.NewList(carried)
	return projection, nil
}

func changedEagerTool(req model.Request) bool {
	if req.ToolUpdates().Len() == 0 {
		return false
	}
	eager := make(map[string]bool)
	for _, definition := range req.Tools().All() {
		eager[definition.Name()] = !definition.Deferred()
	}
	for _, update := range req.ToolUpdates().All() {
		for _, definition := range update.Added.All() {
			if eager[definition.Name()] {
				return true
			}
			eager[definition.Name()] = !definition.Deferred()
		}
		for _, name := range update.Removed.All() {
			if eager[name] {
				return true
			}
			delete(eager, name)
		}
	}
	return false
}

// historicalToolContext preserves old exchanges as readable data in a new
// prefix. Signed Interactions steps in the canonical history stay immutable.
// A rebuilt message carries tool results only to hold a result's images.
// Outside user content, tool results are where a message may carry images
// and where model.PrepareImageInput still reaches them.
func historicalToolContext(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]model.Message, len(messages))
	for i, message := range messages {
		switch message.Role() {
		case model.Assistant:
			out[i] = message.WithReplay(model.Replay{}).WithoutReasoning().WithToolCalls(nil).WithToolResults(nil)
			if message.ToolCalls().Len() != 0 {
				in := out[i].Input()
				in.Content = nil
				for _, call := range message.ToolCalls().All() {
					in.Text += "\nHistorical tool call " + call.Name() + " with arguments " + call.Arguments().String()
				}
				out[i] = model.NewMessage(in)
			}
		case model.Tool:
			var content []model.ContentPart
			var images []model.ToolResult
			for _, result := range message.ToolResults().All() {
				envelope := result.PreparedEnvelope().String()
				content = append(content, model.ContentPart{Text: "Historical tool result for " + result.Name() + ": " + envelope})
				if parts := imageParts(result.Content()); len(parts) != 0 {
					images = append(images, model.NewToolResult(model.ToolResultInput{Content: parts}))
				}
			}
			out[i] = model.NewMessage(model.MessageInput{Role: model.Assistant, Content: content, ToolResults: images})
		default:
			out[i] = message
		}
	}
	return out, nil
}

// rebuiltImages returns the images historicalToolContext kept with message i.
// It relies on conversation.ProjectToolPrefix marking the rebuilt prefix with
// the request's replay start, which only a tool retrieval model rebuilds. Tool
// results on any other assistant message are not sent.
func (m *Model) rebuiltImages(req model.Request, i int, message model.Message) []model.ContentPart {
	if m.toolRetrieval == "" || i >= req.ToolReplayStart() {
		return nil
	}
	var images []model.ContentPart
	for _, result := range message.ToolResults().All() {
		images = append(images, imageParts(result.Content())...)
	}
	return images
}

func imageParts(parts []model.ContentPart) []model.ContentPart {
	var images []model.ContentPart
	for _, part := range parts {
		if !part.Image.Empty() {
			images = append(images, part)
		}
	}
	return images
}

// ToolLoadingCapabilities describes the selected Interactions tool protocol.
func (m *Model) ToolLoadingCapabilities() model.ToolLoadingCapabilities {
	return model.ToolLoadingCapabilities{
		HybridSearch:        m.toolRetrieval == "client",
		RetainToolExposures: m.toolRetrieval != "",
	}
}

// Generate sends the complete working context without server-managed state.
func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	fields, err := m.input(req)
	if err != nil {
		return model.Response{}, err
	}
	if servers := req.ProviderMCP(); servers.Len() > 0 {
		if err := m.addProviderMCP(ctx, servers, fields); err != nil {
			return model.Response{}, err
		}
	}
	body, err := m.client.Post(ctx, "v1beta/interactions", fields, m.options)
	if err != nil {
		return model.Response{}, err
	}
	return m.response(body)
}

var _ model.Model = (*Model)(nil)

// CountInputTokens cannot count opaque Interactions replay through another API.
func (m *Model) CountInputTokens(context.Context, model.Request) (model.TokenCount, error) {
	return model.TokenCount{}, model.ErrTokenCountingUnsupported
}

// InputContextWindow returns usable input tokens, loading metadata when needed.
func (m *Model) InputContextWindow(ctx context.Context) (int64, error) {
	return m.inputWindow.Tokens(ctx)
}

// ConnectionConfig returns an owned snapshot of this model's connection policy.
func (m *Model) ConnectionConfig() provider.ConnectionConfig { return m.client.Connection.Clone() }

// ClientConfig configures reusable transport and authentication, separate from models.
type ClientConfig struct {
	BaseURL    string
	HTTPClient *http.Client
	Connection provider.ConnectionConfig
}

// Client owns immutable connection settings. It supports concurrent use.
type Client struct{ config ClientConfig }

// ProviderID identifies the native protocol.
func (*Client) ProviderID() string { return providerID }

// ProviderID identifies the typed model configuration's provider.
func (ModelConfig) ProviderID() string { return providerID }

// NewClient snapshots connection settings without retrieving secrets or making requests.
func NewClient(cfg ClientConfig) (*Client, error) {
	cfg.Connection = cfg.Connection.Clone()
	if err := cfg.Connection.Validate(); err != nil {
		return nil, err
	}
	baseURL, err := wire.ClientBaseURL(cfg.Connection, cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	cfg.BaseURL = baseURL
	return &Client{config: cfg}, nil
}

func (c *Client) transport() wire.HTTP {
	baseURL := c.config.BaseURL
	if baseURL == "" {
		baseURL = officialBaseURL
	}
	return wire.HTTP{
		BaseURL: baseURL, Connection: c.config.Connection, Provider: providerID,
		Client: c.config.HTTPClient, DirectKeyHeader: "X-Goog-Api-Key",
	}
}

// ConnectionConfig returns an owned connection snapshot without retrieving credentials.
func (c *Client) ConnectionConfig() provider.ConnectionConfig { return c.config.Connection.Clone() }

// ProviderID identifies the model adapter without reading credentials.
func (m *Model) ProviderID() string { return providerID }

// Options configures stateless Interactions. Budgets and explicit caching from
// generateContent are deliberately not represented. SelectModel snapshots all values.
type Options struct {
	ThinkingSummaries string                     `json:"thinking_summaries,omitempty" yaml:"thinking_summaries,omitempty"`
	Seed              *int                       `json:"seed,omitempty" yaml:"seed,omitempty"`
	StopSequences     []string                   `json:"stop_sequences,omitempty" yaml:"stop_sequences,omitempty"`
	ToolChoice        *ToolChoice                `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	ResponseFormat    *TextFormat                `json:"-" yaml:"response_format,omitempty"`
	ServiceTier       string                     `json:"-" yaml:"service_tier,omitempty"`
	ExtraBody         map[string]json.RawMessage `json:"-" yaml:"-"`
}

// ToolChoice selects a mode, optionally restricted to named functions.
type ToolChoice struct {
	Mode             string   `json:"mode" yaml:"mode,omitempty"`
	AllowedFunctions []string `json:"tools,omitempty" yaml:"tools,omitempty"`
}

func (c ToolChoice) MarshalJSON() ([]byte, error) {
	if len(c.AllowedFunctions) == 0 {
		return json.Marshal(c.Mode)
	}
	return json.Marshal(map[string]any{"allowed_tools": map[string]any{"mode": c.Mode, "tools": c.AllowedFunctions}})
}

type TextFormat struct {
	Type     string         `json:"type" yaml:"type,omitempty"`
	MIMEType string         `json:"mime_type,omitempty" yaml:"mime_type,omitempty"`
	Schema   map[string]any `json:"schema,omitempty" yaml:"schema,omitempty"`
}

func (o Options) freeze() (map[string]json.RawMessage, error) {
	generation, err := wire.Object(o)
	if err != nil {
		return nil, err
	}
	fields := map[string]json.RawMessage{}
	if len(generation) > 0 {
		fields["generation_config"], _ = json.Marshal(generation)
	}
	if o.ResponseFormat != nil {
		fields["response_format"], err = json.Marshal(o.ResponseFormat)
		if err != nil {
			return nil, err
		}
	}
	if o.ServiceTier != "" {
		fields["service_tier"], _ = json.Marshal(o.ServiceTier)
	}
	if _, ok := o.ExtraBody["cached_content"]; ok {
		return nil, fmt.Errorf("Interactions does not support explicit caching")
	}
	if raw, ok := o.ExtraBody["generation_config"]; ok {
		var g map[string]json.RawMessage
		if err := json.Unmarshal(raw, &g); err != nil {
			return nil, err
		}
		if g == nil {
			return nil, fmt.Errorf("generation_config must be an object")
		}
		for _, key := range []string{"max_output_tokens", "thinking_budget", "thinking_config", "include_thoughts"} {
			if _, ok := g[key]; ok {
				return nil, fmt.Errorf("generation_config.%s is unsupported or owned by ZenLoop", key)
			}
		}
	}
	for _, key := range []string{"model", "input", "system_instruction", "tools", "store", "stream", "background", "previous_interaction_id", "agent", "agent_config", "continuation_token", "environment", "webhook_config"} {
		if _, ok := o.ExtraBody[key]; ok {
			return nil, fmt.Errorf("option %q is owned by ZenLoop", key)
		}
	}
	if err := wire.Merge(fields, o.ExtraBody); err != nil {
		return nil, err
	}
	return fields, nil
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type functionTool struct {
	Type         string            `json:"type"`
	Name         string            `json:"name,omitempty"`
	Description  string            `json:"description,omitempty"`
	Parameters   any               `json:"parameters,omitzero"`
	Deferred     bool              `json:"defer_loading,omitempty"`
	Execution    string            `json:"execution,omitempty"`
	URL          string            `json:"url,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	AllowedTools []string          `json:"allowed_tools,omitempty"`
}

func function(definition model.ToolDefinition) functionTool {
	return functionTool{Type: "function", Name: definition.Name(), Description: definition.Description(),
		Parameters: conversation.ToolParameters(definition.Parameters(), false)}
}

func (m *Model) input(req model.Request) (map[string]any, error) {
	if err := conversation.ValidateImages(m, req); err != nil {
		return nil, err
	}

	compatible := func(native model.Replay) bool {
		return native.Provider() == providerID && native.Model() == m.name && native.Endpoint() == m.client.BaseURL
	}
	messages, err := conversation.PortableHistory(req.Messages(), compatible)
	if err != nil {
		return nil, fmt.Errorf("google: %w", err)
	}

	var history []any
	for i, msg := range messages {
		switch msg.Role() {
		case model.User, model.Developer:
			content := []any{map[string]any{"type": "text", "text": msg.PreparedText()}}
			if conversation.HasImages(msg.Content()) {
				content = nativeContent.Parts(msg.Content())
			}
			history = append(history, map[string]any{"type": "user_input", "content": content})
		case model.Assistant:
			if native := msg.Replay(); compatible(native) {
				for _, step := range native.Blocks().All() {
					history = append(history, step)
				}
			} else {
				if !msg.PreparedText().Empty() {
					history = append(history, map[string]any{"type": "model_output", "content": []any{map[string]any{"type": "text", "text": msg.PreparedText()}}})
				}
				// The images came from tool results, not from the model, so they
				// follow the model output as user input.
				if images := m.rebuiltImages(req, i, msg); len(images) != 0 {
					history = append(history, map[string]any{"type": "user_input", "content": nativeContent.Parts(images)})
				}
				for _, call := range msg.ToolCalls().All() {
					history = append(history, map[string]any{"type": "function_call", "id": conversation.CallID(call), "name": call.Name(), "arguments": call.Arguments()})
				}
			}
		case model.Tool:
			for _, result := range msg.ToolResults().All() {
				var content any
				if m.toolRetrieval == "client" && result.Name() == model.ToolSearchName && !result.HasError() {
					schemaTools := result.SchemaTools()
					declarations := make([]functionTool, schemaTools.Len())
					for i, definition := range schemaTools.All() {
						declarations[i] = function(definition)
					}
					content = declarations
				} else if conversation.HasImages(result.Content()) {
					content = nativeContent.ToolResultParts(result)
				} else {
					content = []any{map[string]any{"type": "text", "text": result.PreparedEnvelope()}}
				}
				history = append(history, map[string]any{"type": "function_result", "call_id": conversation.ResultID(result), "name": result.Name(), "is_error": result.HasError(), "result": content})
			}
		default:
			return nil, fmt.Errorf("google: unsupported history role %q", msg.Role())
		}
	}
	fields := map[string]any{"model": m.name, "input": history, "system_instruction": req.PreparedSystemPrompt(), "store": false, "stream": false}
	definitions := req.ActiveTools()
	tools := make([]functionTool, 0, definitions.Len()+1)
	var descriptions map[string]string
	if m.toolRetrieval == "server" {
		descriptions = req.DeferredNamespaceDescriptions()
		tools = append(tools, functionTool{Type: "tool_search"})
	}
	for _, definition := range definitions.All() {
		d := function(definition)
		switch m.toolRetrieval {
		case "server":
			d.Deferred = definition.Deferred()
			if d.Deferred {
				d.Description += descriptions[d.Name]
			}
		case "client":
			if d.Name == model.ToolSearchName {
				d.Type, d.Execution = "tool_search", "client"
			}
		}
		tools = append(tools, d)
	}
	if len(tools) > 0 {
		fields["tools"] = tools
	}
	return fields, nil
}

// ImageInputFormats reports image formats supported by this adapter.
func (m *Model) ImageInputFormats() []string {
	return []string{"image/png", "image/jpeg", "image/webp"}
}

type responseStep struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	CallID    string          `json:"call_id"`
	Signature string          `json:"signature"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Content   []textContent   `json:"content"`
	Summary   []textContent   `json:"summary"`
	Error     json.RawMessage `json:"error"`
	Result    json.RawMessage `json:"result"`
}

func (m *Model) response(body []byte) (out model.Response, responseErr error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return model.Response{}, fmt.Errorf("google: decode response: %w", err)
	}
	if fields == nil {
		return model.Response{}, fmt.Errorf("google: missing interaction")
	}
	message := model.MessageInput{Role: model.Assistant}
	defer func() { out.Message = model.NewMessage(message) }()
	status := wire.String(fields["status"])
	out = model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant}), Metadata: wire.Metadata(fields)}
	out.Metadata.StopReason = status
	usage := wire.DecodeObject(fields["usage"])
	m.applyUsage(&out, usage)
	var steps []wire.ResponseBlock[responseStep]
	if raw := fields["steps"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &steps); err != nil {
			return out, fmt.Errorf("google: decode steps: %w", err)
		}
	}
	blocks := make([]model.JSON, len(steps))
	for i, raw := range steps {
		blocks[i] = raw.Native
	}
	message.Replay = model.NewReplay(providerID, m.name, m.client.BaseURL, blocks)
	var text strings.Builder
	blocked := false
	var searches map[string]bool
	for _, native := range steps {
		step := native.Projection
		if err := native.Err; err != nil {
			return out, fmt.Errorf("google: decode step: %w", err)
		}
		switch step.Type {
		case "tool_search_call":
			if m.toolRetrieval != "server" || step.ID == "" {
				return out, fmt.Errorf("google: unsupported hosted tool search call")
			}
			if searches == nil {
				searches = make(map[string]bool)
			}
			searches[step.ID] = step.Signature != ""
		case "tool_search_result":
			if m.toolRetrieval != "server" {
				return out, fmt.Errorf("google: unsupported hosted tool search result")
			}
			if searches[step.CallID] && step.Signature != "" {
				var results []struct {
					Type string `json:"type"`
					Name string `json:"name"`
				}
				if len(step.Result) > 0 {
					if err := json.Unmarshal(step.Result, &results); err != nil {
						return out, fmt.Errorf("google: invalid tool search result: %w", err)
					}
				}
				for _, definition := range results {
					if definition.Type == "function" && definition.Name != "" {
						out.LoadedTools = append(out.LoadedTools, definition.Name)
					}
				}
			}
			delete(searches, step.CallID)
		case "function_call":
			if len(step.Arguments) == 0 {
				step.Arguments = json.RawMessage("null")
			}
			arguments := bytes.TrimSpace(step.Arguments)
			if arguments[0] != '{' && !bytes.Equal(arguments, []byte("null")) {
				return out, fmt.Errorf("google: function arguments must be an object")
			}
			message.ToolCalls = append(message.ToolCalls, model.NewToolCall(model.ToolCallInput{ID: step.ID, Name: step.Name, Arguments: step.Arguments}))
		case "model_output":
			if len(step.Error) > 0 && string(step.Error) != "null" {
				blocked = true
			}
			for _, content := range step.Content {
				if content.Type != "text" {
					return out, fmt.Errorf("google: non-text output is unsupported")
				}
				text.WriteString(content.Text)
			}
		case "mcp_server_tool_call", "mcp_server_tool_result":
		case "thought":
			for _, summary := range step.Summary {
				if summary.Type == "text" {
					message.Reasoning = append(message.Reasoning, summary.Text)
				}
			}
		default:
			return out, fmt.Errorf("google: unsupported generated step %q", step.Type)
		}
	}
	message.Text = text.String()
	switch status {
	case "incomplete", "budget_exceeded", "requires_continuation":
		out.StopReason = model.OutputLimit
	case "completed", "requires_action":
		switch {
		case blocked:
			out.StopReason = model.Blocked
		case len(message.ToolCalls) > 0:
			out.StopReason = model.ToolCalls
		case status == "requires_action":
			return out, fmt.Errorf("google: requires_action without function calls")
		default:
			out.StopReason = model.Complete
		}
	default:
		return out, fmt.Errorf("google: unexpected interaction status %q", status)
	}
	return out, nil
}

func (m *Model) applyUsage(out *model.Response, usage map[string]json.RawMessage) {
	out.Usage.CachedInputTokens = wire.Counter(usage["total_cached_tokens"])
	out.Usage.ReasoningTokens = wire.Counter(usage["total_thought_tokens"])
	out.Usage.ToolUseInputTokens = wire.Counter(usage["total_tool_use_tokens"])
	if input := wire.Counter(usage["total_input_tokens"]); input != nil {
		out.Usage.InputTokens = *input
		if *input >= 0 {
			out.InputTokenCount = &model.TokenCount{Known: true, Tokens: *input, Provider: providerID, Model: m.name, Source: model.TokenSourceReportedUsage, Accuracy: model.TokenAccuracyReported}
		}
	}
	if output := wire.Counter(usage["total_output_tokens"]); output != nil {
		out.Usage.OutputTokens = *output
	}
	if total := wire.Counter(usage["total_tokens"]); total != nil {
		out.Usage.TotalTokens = *total
	} else {
		out.Usage.TotalTokens = out.Usage.InputTokens + out.Usage.OutputTokens
		if out.Usage.ReasoningTokens != nil {
			out.Usage.TotalTokens += *out.Usage.ReasoningTokens
		}
		if out.Usage.ToolUseInputTokens != nil {
			out.Usage.TotalTokens += *out.Usage.ToolUseInputTokens
		}
	}
}

// ResetContext starts a new prefix for portable histories. Retained native
// thought blocks cannot be discarded safely under Interactions' stateless
// replay contract, so those histories require a different context policy.
func (m *Model) ResetContext(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, message := range messages {
		for _, result := range message.ToolResults().All() {
			if result.SchemaTools().Len() > 0 || m.toolRetrieval == "client" && result.Name() == model.ToolSearchName {
				return nil, fmt.Errorf("google: retained client tool schemas: %w", model.ErrToolExposureResetUnsafe)
			}
		}
		native := message.Replay()
		if native.Provider() != providerID {
			continue
		}
		for _, step := range native.Blocks().All() {
			var kind struct {
				Type, Name, Signature string
			}
			if err := step.Decode(&kind); err != nil {
				return nil, fmt.Errorf("google: invalid retained replay")
			}
			if kind.Type == "mcp_server_tool_call" || kind.Type == "mcp_server_tool_result" ||
				kind.Type == "tool_search_call" || kind.Type == "tool_search_result" ||
				m.toolRetrieval == "client" && kind.Type == "function_call" && kind.Name == model.ToolSearchName ||
				m.toolRetrieval != "" && (kind.Type == "thought" || kind.Type == "function_call" && kind.Signature != "") {
				return nil, fmt.Errorf("google: retained tool retrieval replay: %w", model.ErrToolExposureResetUnsafe)
			}
			if kind.Type == "thought" {
				return nil, fmt.Errorf("google: context reset with retained native thoughts is unsupported")
			}
		}
	}
	return conversation.ResetHistory(ctx, messages)
}
