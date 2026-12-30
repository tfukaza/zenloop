// Package openai adapts the OpenAI Responses HTTP API. Importing this
// package selects OpenAI; neither the core nor other adapters import it.
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/conversation"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

const (
	providerID      = "openai"
	officialBaseURL = "https://api.openai.com/v1"
)

var nativeContent = conversation.PartEncoder{TextType: "input_text", Image: func(mimeType, data string) map[string]any {
	return map[string]any{"type": "input_image", "image_url": "data:" + mimeType + ";base64," + data, "detail": "auto"}
}}

// ModelConfig selects typed generation settings, separate from connection credentials.
type ModelConfig struct {
	// ReasoningEffort selects the provider-native effort or level. Empty uses the provider default.
	ReasoningEffort string
	// InputContextWindowTokens overrides usable input metadata. Zero discovers
	// official-model limits on demand. Custom routes need an override.
	InputContextWindowTokens int64
	Model                    string
	MaxOutputTokens          int
	Options                  Options
	Discovery                model.ToolDiscoveryMode
}

type Model struct {
	inputWindow       *conversation.InputWindow
	client            wire.HTTP
	name              string
	strictTools       bool
	nativeToolLoading bool
	hostedToolSearch  bool
	toolChoice        json.RawMessage
	maxTokens         int
	options           map[string]json.RawMessage
	countOptions      map[string]json.RawMessage
}

// SelectModel validates and snapshots typed model settings without I/O.
func (c *Client) SelectModel(config model.Config) (model.Model, error) {
	cfg, ok := config.(ModelConfig)
	if !ok {
		return nil, fmt.Errorf("openai: invalid model configuration %T", config)
	}
	return c.bind(cfg)
}

func (c *Client) bind(cfg ModelConfig) (*Model, error) {
	maxTokens, err := conversation.ValidateModelConfig(cfg.InputContextWindowTokens, cfg.Model, cfg.MaxOutputTokens)
	if err != nil {
		return nil, fmt.Errorf("openai: %w", err)
	}
	fields, err := cfg.Options.freeze()
	if err != nil {
		return nil, fmt.Errorf("openai: %w", err)
	}
	if err := wire.MergeStringOption(fields, cfg.ReasoningEffort, "reasoning", "effort"); err != nil {
		return nil, err
	}
	transport := c.transport()
	direct := c.usesPublishedLimits(transport.BaseURL)
	if err := cfg.Discovery.Validate(); err != nil {
		return nil, fmt.Errorf("openai: %w", err)
	}
	supportsHosted := direct && cfg.Model == "gpt-6-luna"
	hostedToolSearch := cfg.Discovery == model.ToolDiscoveryProvider || cfg.Discovery == "" && supportsHosted
	if hostedToolSearch && !supportsHosted {
		return nil, fmt.Errorf("openai: provider discovery requires a supported direct model")
	}
	nativeToolLoading := hostedToolSearch || cfg.Options.NativeToolLoading && direct &&
		(cfg.Model == "gpt-6-luna" || cfg.Model == "gpt-6.1-terra" || cfg.Model == "gpt-6.2-sol")

	countFields := map[string]json.RawMessage{}
	toolChoice := fields["tool_choice"]
	delete(fields, "tool_choice")
	for _, key := range []string{"parallel_tool_calls", "text", "reasoning", "truncation"} {
		if value, ok := fields[key]; ok {
			countFields[key] = value
		}
	}
	window := conversation.NewInputWindow(cfg.InputContextWindowTokens, maxTokens, transport.BaseURL, officialBaseURL, transport.Connection.Gateway != nil, cfg.Model, c.ModelInfo)
	return &Model{inputWindow: window, client: transport, name: cfg.Model, strictTools: cfg.Options.StrictTools != nil && *cfg.Options.StrictTools,
		nativeToolLoading: nativeToolLoading, hostedToolSearch: hostedToolSearch, toolChoice: toolChoice, maxTokens: maxTokens, options: fields, countOptions: countFields}, nil
}

// ModelID returns the configured model identifier without performing I/O.
func (m *Model) ModelID() string { return m.name }

func (m *Model) acceptsDeveloperMessages() bool {
	return m.client.Connection.Gateway == nil && strings.TrimRight(m.client.BaseURL, "/") == officialBaseURL
}

// PromotesRuntimeContext enables prompt baseline refresh for the direct model
// qualified with conflicting runtime facts in the 500k placement probe.
func (m *Model) PromotesRuntimeContext() bool {
	return m.acceptsDeveloperMessages() && m.name == "gpt-6-luna"
}

// ToolLoadingCapabilities describes the selected Responses tool protocol.
func (m *Model) ToolLoadingCapabilities() model.ToolLoadingCapabilities {
	return model.ToolLoadingCapabilities{InlineUpdates: m.nativeToolLoading}
}

// ToolHooks supplies the selected Responses request projection.
func (m *Model) ToolHooks() model.ToolHooks {
	hooks := model.ToolHooks{ValidateProviderMCP: m.validateProviderMCP}
	if m.nativeToolLoading {
		hooks.HostedDeferredSearch = func() bool { return m.hostedToolSearch }
		hooks.ProjectToolRequest = m.projectToolRequest
	}
	return hooks
}

func (m *Model) projectToolRequest(ctx context.Context, req model.Request) (model.ToolRequestProjection, error) {
	restart := m.hostedToolSearch && hostedCatalogChanged(req)
	return conversation.ProjectToolPrefix(ctx, req, restart, m.ResetContext)
}

func hostedCatalogChanged(req model.Request) bool {
	if req.ToolUpdates().Len() == 0 {
		return false
	}
	deferred := make(map[string]bool)
	for _, definition := range req.Tools().All() {
		if definition.Deferred() {
			deferred[definition.Name()] = true
		}
	}
	for _, update := range req.ToolUpdates().All() {
		for _, definition := range update.Added.All() {
			if definition.Deferred() || deferred[definition.Name()] {
				return true
			}
		}
		for _, name := range update.Removed.All() {
			if deferred[name] {
				return true
			}
		}
	}
	return false
}

func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	fields, err := m.input(req)
	if err != nil {
		return model.Response{}, err
	}
	if err := m.authorizeProviderMCP(ctx, req, fields); err != nil {
		return model.Response{}, err
	}
	fields["store"] = false
	fields["max_output_tokens"] = m.maxTokens
	fields["include"] = []string{"reasoning.encrypted_content"}
	body, err := m.client.Post(ctx, "responses", fields, m.options)
	if err != nil {
		return model.Response{}, err
	}
	return m.response(req, body)
}

var _ model.Model = (*Model)(nil)

// CountInputTokens counts the complete native input without generating output.
func (m *Model) CountInputTokens(ctx context.Context, req model.Request) (model.TokenCount, error) {
	if hasProviderMCP(req.ProviderMCP()) {
		return model.TokenCount{}, model.ErrTokenCountingUnsupported
	}
	fields, err := m.input(req)
	if err != nil {
		return model.TokenCount{}, err
	}
	body, err := m.client.Post(ctx, "responses/input_tokens", fields, m.countOptions)
	if err != nil {
		return model.TokenCount{}, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return model.TokenCount{}, fmt.Errorf("openai: decode count: %w", err)
	}
	count := wire.Counter(raw["input_tokens"])
	if count == nil || *count < 0 {
		return model.TokenCount{}, fmt.Errorf("openai: counting response requires nonnegative input_tokens")
	}
	return model.TokenCount{Known: true, Tokens: *count, Provider: providerID, Model: m.name, Source: model.TokenSourceCountingEndpoint, Accuracy: model.TokenAccuracyExact}, nil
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
	Headers    http.Header
}

// Client owns immutable connection settings. It supports concurrent use.
type Client struct {
	config  ClientConfig
	headers http.Header
}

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
	headers := cfg.Headers.Clone()
	headers.Del("Authorization")
	if cfg.Connection.Gateway != nil {
		headers = nil
	}
	return &Client{config: cfg, headers: headers}, nil
}

// WithEnvironment applies OpenAI's optional host endpoint and header variables.
func WithEnvironment(cfg ClientConfig) ClientConfig {
	if cfg.Connection.Gateway != nil {
		return cfg
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = os.Getenv("OPENAI_BASE_URL")
	}
	headers := http.Header{}
	if org, ok := os.LookupEnv("OPENAI_ORG_ID"); ok {
		headers.Set("OpenAI-Organization", org)
	}
	if project, ok := os.LookupEnv("OPENAI_PROJECT_ID"); ok {
		headers.Set("OpenAI-Project", project)
	}
	for _, line := range strings.Split(os.Getenv("OPENAI_CUSTOM_HEADERS"), "\n") {
		if key, value, ok := strings.Cut(line, ":"); ok {
			headers.Set(strings.TrimSpace(key), strings.TrimSpace(value))
		}
	}
	for name, values := range cfg.Headers {
		headers[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
	}
	cfg.Headers = headers
	return cfg
}

// ConnectionConfig returns an owned connection snapshot without retrieving credentials.
func (c *Client) ConnectionConfig() provider.ConnectionConfig { return c.config.Connection.Clone() }

// ProviderID identifies the model adapter without reading credentials.
func (m *Model) ProviderID() string { return providerID }

// Options configures OpenAI Responses requests. SelectModel snapshots the options.
type Options struct {
	Reasoning            *ReasoningOptions          `json:"reasoning,omitempty" yaml:"reasoning,omitempty"`
	Text                 *TextOptions               `json:"text,omitempty" yaml:"text,omitempty"`
	Temperature          *float64                   `json:"temperature,omitempty" yaml:"temperature,omitempty"`
	TopP                 *float64                   `json:"top_p,omitempty" yaml:"top_p,omitempty"`
	ParallelToolCalls    *bool                      `json:"parallel_tool_calls,omitempty" yaml:"parallel_tool_calls,omitempty"`
	ToolChoice           *ToolChoice                `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	StrictTools          *bool                      `json:"-" yaml:"strict_tools,omitempty"`
	NativeToolLoading    bool                       `json:"-" yaml:"native_tool_loading,omitempty"`
	ServiceTier          string                     `json:"service_tier,omitempty" yaml:"service_tier,omitempty"`
	PromptCacheKey       string                     `json:"prompt_cache_key,omitempty" yaml:"prompt_cache_key,omitempty"`
	PromptCacheOptions   *PromptCacheOptions        `json:"prompt_cache_options,omitempty" yaml:"prompt_cache_options,omitempty"`
	PromptCacheRetention string                     `json:"prompt_cache_retention,omitempty" yaml:"prompt_cache_retention,omitempty"`
	ExtraBody            map[string]json.RawMessage `json:"-" yaml:"-"`
}
type ReasoningOptions struct {
	Summary string `json:"summary,omitempty" yaml:"summary,omitempty"`
	Context string `json:"context,omitempty" yaml:"context,omitempty"`
}
type TextOptions struct {
	Verbosity string      `json:"verbosity,omitempty" yaml:"verbosity,omitempty"`
	Format    *TextFormat `json:"format,omitempty" yaml:"format,omitempty"`
}
type TextFormat struct {
	Type   string         `json:"type" yaml:"type,omitempty"`
	Name   string         `json:"name,omitempty" yaml:"name,omitempty"`
	Schema map[string]any `json:"schema,omitempty" yaml:"schema,omitempty"`
	Strict *bool          `json:"strict,omitempty" yaml:"strict,omitempty"`
}

// ToolChoice selects auto, none, required, or a named function.
type ToolChoice struct {
	Type string `yaml:"type"`
	Name string `yaml:"name"`
}

func (c ToolChoice) MarshalJSON() ([]byte, error) {
	if c.Type == "function" {
		if c.Name == "" {
			return nil, fmt.Errorf("function tool choice requires a name")
		}
		return json.Marshal(map[string]string{"type": "function", "name": c.Name})
	}
	if c.Name != "" {
		return nil, fmt.Errorf("tool name requires function choice")
	}
	return json.Marshal(c.Type)
}

type PromptCacheOptions struct {
	Mode                 string `json:"mode,omitempty" yaml:"mode,omitempty"`
	TTL                  string `json:"ttl,omitempty" yaml:"ttl,omitempty"`
	ComparisonResponseID string `json:"comparison_response_id,omitempty" yaml:"comparison_response_id,omitempty"`
}

func (o Options) freeze() (map[string]json.RawMessage, error) {
	if o.Temperature != nil && (*o.Temperature < 0 || *o.Temperature > 2) {
		return nil, fmt.Errorf("temperature must be between 0 and 2")
	}
	if o.TopP != nil && (*o.TopP < 0 || *o.TopP > 1) {
		return nil, fmt.Errorf("top_p must be between 0 and 1")
	}
	fields, err := wire.Options(o, o.ExtraBody, "model", "input", "instructions", "tools", "max_output_tokens", "store", "stream", "stream_options", "background", "previous_response_id", "conversation", "include", "context_management", "prompt", "generate")
	if err != nil {
		return nil, err
	}
	var cache map[string]json.RawMessage
	if json.Unmarshal(fields["prompt_cache_options"], &cache) == nil {
		if raw, present := cache["prewarm"]; present {
			var prewarm bool
			if json.Unmarshal(raw, &prewarm) != nil || prewarm {
				return nil, fmt.Errorf("cache prewarming is not supported by the agent loop")
			}
		}
	}
	return fields, nil
}

type functionTool struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters,omitzero"`
	Strict      bool   `json:"strict"`
	Deferred    bool   `json:"defer_loading,omitempty"`
}

func (m *Model) function(d model.ToolDefinition) functionTool {
	return functionTool{Type: "function", Name: d.Name(), Description: d.Description(),
		Parameters: conversation.ToolParameters(d.Parameters(), m.strictTools), Strict: m.strictTools,
		Deferred: m.hostedToolSearch && d.Deferred()}
}

// input builds the shared generation/counting fields without SDK marshalers.
// Native assistant items remain raw; all other fields use ordinary JSON values.
func (m *Model) input(req model.Request) (map[string]any, error) {
	if err := conversation.ValidateImages(m, req); err != nil {
		return nil, err
	}

	compatible := func(native model.Replay) bool {
		return native.Provider() == providerID && native.Model() == m.name && native.Endpoint() == m.client.BaseURL
	}
	history, err := conversation.PortableHistory(req.Messages(), compatible)
	if err != nil {
		return nil, fmt.Errorf("openai: %w", err)
	}

	input := make([]any, 0, req.Messages().Len())
	developer := m.acceptsDeveloperMessages()
	updates := req.ToolUpdates()
	var declared map[string]model.ToolDefinition
	if !m.nativeToolLoading {
		updates = model.List[model.ToolUpdate]{}
	} else {
		declared = make(map[string]model.ToolDefinition, req.Tools().Len())
		var eager []functionTool
		for _, definition := range req.Tools().All() {
			declared[definition.Name()] = definition
			if !m.hostedToolSearch || !definition.Deferred() {
				eager = append(eager, m.function(definition))
			}
		}
		if len(eager) > 0 {
			input = append(input, additionalTools(eager))
		}
	}
	nextUpdate := 0
	boundary := req.Messages().Len() - req.RequestOnlyMessages().Len()
	for i := 0; i <= len(history); i++ {
		for nextUpdate < updates.Len() && updates.At(nextUpdate).BeforeMessage == i {
			update := updates.At(nextUpdate)
			nextUpdate++
			if i > boundary {
				return nil, fmt.Errorf("openai: inline tool update falls in temporary context")
			}
			added := make([]functionTool, 0, update.Added.Len())
			var replacements []string
			for _, definition := range update.Added.All() {
				name := definition.Name()
				previous, exists := declared[name]
				if exists && previous.WithExposureVersion(0) == definition.WithExposureVersion(0) {
					continue
				}
				if m.hostedToolSearch && (definition.Deferred() || exists && previous.Deferred()) {
					return nil, fmt.Errorf("openai: hosted tool %q requires a refreshed catalog", name)
				}
				if exists {
					replacements = append(replacements, name)
				}
				declared[name] = definition
				added = append(added, m.function(definition))
			}
			if len(replacements) > 0 {
				input = append(input, map[string]any{"role": "developer", "content": "The following declarations update only " + strings.Join(replacements, ", ") + ". Other permitted tools previously declared remain available."})
			}
			if len(added) > 0 {
				input = append(input, additionalTools(added))
			}
		}
		if i == len(history) {
			break
		}
		msg := history[i]
		switch msg.Role() {
		case model.User:
			content := any(msg.PreparedText())
			if conversation.HasImages(msg.Content()) {
				content = nativeContent.Parts(msg.Content())
			}
			input = append(input, map[string]any{"role": "user", "content": content})
		case model.Developer:
			role := "user"
			if developer {
				role = "developer"
			}
			input = append(input, map[string]any{"role": role, "content": msg.PreparedText()})
		case model.Assistant:
			if native := msg.Replay(); compatible(native) {
				for _, item := range native.Blocks().All() {
					input = append(input, item)
				}
			} else {
				if !msg.PreparedText().Empty() {
					input = append(input, map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": msg.PreparedText()}}})
				}
				for _, call := range msg.ToolCalls().All() {
					input = append(input, map[string]any{"type": "function_call", "call_id": conversation.CallID(call), "name": call.Name(), "arguments": call.Arguments().String()})
				}
			}
		case model.Tool:
			for _, r := range msg.ToolResults().All() {
				text := any(r.PreparedEnvelope())
				if conversation.HasImages(r.Content()) {
					text = nativeContent.ToolResultParts(r)
				}
				input = append(input, map[string]any{"type": "function_call_output", "call_id": conversation.ResultID(r), "output": text})
			}
		default:
			return nil, fmt.Errorf("openai: unsupported history role %q", msg.Role())
		}
	}
	if nextUpdate < updates.Len() {
		return nil, fmt.Errorf("openai: invalid inline tool update position")
	}
	fields := map[string]any{"model": m.name, "instructions": req.PreparedSystemPrompt(), "parallel_tool_calls": true}
	if len(input) > 0 {
		fields["input"] = input
	}
	definitions := req.ActiveTools()
	if m.nativeToolLoading {
		definitions = req.Tools()
	}
	tools, err := m.leadingTools(req, definitions)
	if err != nil {
		return nil, err
	}
	if len(tools) > 0 {
		fields["tools"] = tools
	}
	choice, err := m.currentToolChoice(req, updates)
	if err != nil {
		return nil, err
	}
	if choice != nil {
		fields["tool_choice"] = choice
	}
	return fields, nil
}

func additionalTools(tools []functionTool) map[string]any {
	return map[string]any{"type": "additional_tools", "role": "developer", "tools": tools}
}

func (m *Model) currentToolChoice(req model.Request, updates model.List[model.ToolUpdate]) (any, error) {
	active := req.ActiveTools()
	var configured any
	if len(m.toolChoice) > 0 {
		configured = m.toolChoice
	}
	if !m.nativeToolLoading || updates.Len() == 0 && configured == nil {
		return configured, nil
	}
	activeNames := make(map[string]bool, active.Len())
	for _, d := range active.All() {
		activeNames[d.Name()] = true
	}
	restrict := false
	for _, update := range updates.All() {
		for _, name := range update.Removed.All() {
			restrict = restrict || !activeNames[name]
		}
	}
	mode := "auto"
	var allowed []map[string]any
	if configured != nil {
		switch string(m.toolChoice) {
		case `"none"`:
			return configured, nil
		case `"required"`:
			if active.Len() == 0 && !hasProviderMCP(req.ProviderMCP()) {
				return nil, fmt.Errorf("openai: tool choice requires a callable tool")
			}
			mode = "required"
		case `"auto"`:
		default:
			var choice struct {
				Type, Mode, Name string
				Tools            []map[string]any
			}
			if json.Unmarshal(m.toolChoice, &choice) != nil {
				return nil, fmt.Errorf("openai: invalid configured tool choice")
			}
			switch choice.Type {
			case "function":
				if !activeNames[choice.Name] {
					return nil, fmt.Errorf("openai: configured tool %q has been removed", choice.Name)
				}
				return configured, nil
			case "allowed_tools":
				mode = choice.Mode
				allowed = make([]map[string]any, 0, len(choice.Tools))
				for _, definition := range choice.Tools {
					name, _ := definition["name"].(string)
					if definition["type"] != "function" || activeNames[name] {
						allowed = append(allowed, definition)
					}
				}
				restrict = restrict || len(allowed) != len(choice.Tools)
			default:
				if restrict {
					return nil, fmt.Errorf("openai: configured tool choice is incompatible with removed tools")
				}
			}
		}
	}
	if !restrict {
		return configured, nil
	}
	if allowed == nil {
		for _, definition := range active.All() {
			allowed = append(allowed, map[string]any{"type": "function", "name": definition.Name()})
		}
		for _, server := range req.ProviderMCP().All() {
			if server.AllowedTools == nil || len(server.AllowedTools) > 0 {
				allowed = append(allowed, map[string]any{"type": "mcp", "server_label": server.Name})
			}
		}
		if len(allowed) != 0 && m.hostedToolSearch {
			allowed = append(allowed, map[string]any{"type": "tool_search"})
		}
	}
	if len(allowed) == 0 {
		if mode == "required" {
			return nil, fmt.Errorf("openai: tool choice requires a callable tool after removal")
		}
		return "none", nil
	}
	return map[string]any{"type": "allowed_tools", "mode": mode, "tools": allowed}, nil
}

// ImageInputFormats reports image formats supported by this adapter.
func (m *Model) ImageInputFormats() []string {
	return model.ImageFormats()
}

// responseMetadata reads the diagnostics of a Responses envelope.
func responseMetadata(fields map[string]json.RawMessage) model.Metadata {
	metadata := wire.Metadata(fields)
	metadata.StopReason = wire.String(fields["status"])
	if len(fields["reasoning"]) > 0 {
		var reasoning struct {
			Context string `json:"context"`
		}
		_ = json.Unmarshal(fields["reasoning"], &reasoning)
		metadata.ReasoningContext = reasoning.Context
	}
	metadata.PromptCacheDiagnostics = bytes.Clone(fields["prompt_cache_diagnostics"])
	return metadata
}

type responseItem struct {
	Type        string                                 `json:"type"`
	Role        string                                 `json:"role"`
	Status      string                                 `json:"status"`
	CallID      string                                 `json:"call_id"`
	Name        string                                 `json:"name"`
	Arguments   json.RawMessage                        `json:"arguments"`
	Async       bool                                   `json:"async"`
	ServerLabel string                                 `json:"server_label"`
	Namespace   string                                 `json:"namespace"`
	Execution   string                                 `json:"execution"`
	Tools       []responseTool                         `json:"tools"`
	Content     []struct{ Type, Text, Refusal string } `json:"content"`
	Summary     []struct{ Text string }                `json:"summary"`
}

type responseTool struct {
	Type  string         `json:"type"`
	Name  string         `json:"name"`
	Tools []responseTool `json:"tools"`
}

func (m *Model) response(req model.Request, body []byte) (out model.Response, responseErr error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return model.Response{}, fmt.Errorf("openai: decode response: %w", err)
	}
	if fields == nil {
		return model.Response{}, fmt.Errorf("openai: missing response")
	}
	var native []wire.ResponseBlock[responseItem]
	message := model.MessageInput{Role: model.Assistant}
	defer func() { out.Message = model.NewMessage(message) }()
	out = model.Response{Metadata: responseMetadata(fields)}
	if raw := fields["output"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &native); err != nil {
			return out, fmt.Errorf("openai: decode output: %w", err)
		}
	}
	blocks := make([]model.JSON, len(native))
	for i, raw := range native {
		blocks[i] = raw.Native
	}
	message.Replay = model.NewReplay(providerID, m.name, m.client.BaseURL, blocks)
	usage := wire.DecodeObject(fields["usage"])
	setTotal := func(key string, target *int64) {
		if count := wire.Counter(usage[key]); count != nil {
			*target = *count
		}
	}
	setTotal("input_tokens", &out.Usage.InputTokens)
	setTotal("output_tokens", &out.Usage.OutputTokens)
	setTotal("total_tokens", &out.Usage.TotalTokens)
	inputDetails := wire.DecodeObject(usage["input_tokens_details"])
	out.Usage.CachedInputTokens = wire.Counter(inputDetails["cached_tokens"])
	out.Usage.CacheWriteTokens = wire.Counter(inputDetails["cache_write_tokens"])
	out.Usage.ReasoningTokens = wire.Counter(wire.DecodeObject(usage["output_tokens_details"])["reasoning_tokens"])
	if count := wire.Counter(usage["input_tokens"]); count != nil && *count >= 0 {
		out.InputTokenCount = &model.TokenCount{Known: true, Tokens: *count, Provider: providerID, Model: m.name, Source: model.TokenSourceReportedUsage, Accuracy: model.TokenAccuracyReported}
	}
	var text strings.Builder
	refused, partial := false, false
	pendingSearch := false
	namespaces := m.namespaces(req)
	serverLabels := make(map[string]bool, req.ProviderMCP().Len())
	for _, server := range req.ProviderMCP().All() {
		if server.AllowedTools == nil || len(server.AllowedTools) > 0 {
			serverLabels[server.Name] = true
		}
	}
	for _, raw := range native {
		item := raw.Projection
		if err := raw.Err; err != nil {
			return out, fmt.Errorf("openai: decode output item: %w", err)
		}
		if item.Status != "" && item.Status != "completed" && item.Type != "mcp_call" && item.Type != "mcp_list_tools" {
			partial = true
		}
		switch item.Type {
		case "message":
			if item.Role != "assistant" {
				return out, fmt.Errorf("openai: unexpected generated role %q", item.Role)
			}
			for _, block := range item.Content {
				switch block.Type {
				case "output_text":
					text.WriteString(block.Text)
				case "refusal":
					refused = true
					text.WriteString(block.Refusal)
				default:
					return out, fmt.Errorf("openai: unsupported message content %q", block.Type)
				}
			}
		case "function_call":
			// Responses may qualify an individually loaded function with its own name.
			namespace := namespaces[item.Name]
			if item.Async || item.Namespace != "" && item.Namespace != namespace &&
				(!m.nativeToolLoading || namespace != "" || item.Namespace != item.Name) {
				return out, fmt.Errorf("openai: asynchronous or namespaced function calls are unsupported")
			}
			var arguments string
			if len(item.Arguments) > 0 {
				if err := json.Unmarshal(item.Arguments, &arguments); err != nil {
					return out, fmt.Errorf("openai: decode function arguments: %w", err)
				}
			}
			message.ToolCalls = append(message.ToolCalls, model.NewToolCall(model.ToolCallInput{ID: item.CallID, Name: item.Name, Arguments: json.RawMessage(arguments)}))
		case "reasoning":
			for _, summary := range item.Summary {
				message.Reasoning = append(message.Reasoning, summary.Text)
			}
		case "mcp_list_tools", "mcp_call":
			if !serverLabels[item.ServerLabel] {
				return out, fmt.Errorf("openai: output refers to an unconfigured MCP server")
			}
		case "mcp_approval_request":
			return out, fmt.Errorf("openai: unexpected MCP approval request")
		case "tool_search_call":
			if !m.hostedToolSearch || item.Execution != "server" || item.CallID != "" {
				return out, fmt.Errorf("openai: unsupported tool search call")
			}
			pendingSearch = item.Status == "completed"
		case "tool_search_output":
			if !m.hostedToolSearch || item.Execution != "server" || item.CallID != "" {
				return out, fmt.Errorf("openai: unsupported tool search output")
			}
			if pendingSearch && item.Status == "completed" {
				for _, definition := range item.Tools {
					if definition.Type == "function" && definition.Name != "" {
						out.LoadedTools = append(out.LoadedTools, definition.Name)
					} else if definition.Type == "namespace" {
						for _, loaded := range definition.Tools {
							if loaded.Type == "function" && loaded.Name != "" &&
								(namespaces[loaded.Name] == definition.Name || namespaces[loaded.Name] == "" && loaded.Name == definition.Name) {
								out.LoadedTools = append(out.LoadedTools, loaded.Name)
							}
						}
					}
				}
			}
			pendingSearch = false
		default:
			return out, fmt.Errorf("openai: unsupported output item %q", item.Type)
		}
	}
	message.Text = text.String()
	switch status := wire.String(fields["status"]); status {
	case "incomplete":
		if wire.String(wire.DecodeObject(fields["incomplete_details"])["reason"]) == "content_filter" {
			out.StopReason = model.Blocked
		} else {
			out.StopReason = model.OutputLimit
		}
	case "completed":
		switch {
		case partial:
			out.StopReason = model.OutputLimit
		case refused:
			out.StopReason = model.Refusal
		case len(message.ToolCalls) > 0:
			out.StopReason = model.ToolCalls
		default:
			out.StopReason = model.Complete
		}
	default:
		return out, fmt.Errorf("openai: unexpected response status %q: %s", status, wire.String(wire.DecodeObject(fields["error"])["message"]))
	}
	return out, nil
}

// ResetContext explicitly starts a new prefix using visible text and tool exchanges.
// Native reasoning/replay is discarded only in this returned copy.
func (m *Model) ResetContext(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	for _, message := range messages {
		if message.Replay().Provider() != providerID {
			continue
		}
		for _, block := range message.Replay().Blocks().All() {
			var item struct{ Type string }
			if err := block.Decode(&item); err != nil {
				return nil, fmt.Errorf("openai: invalid retained replay: %w", err)
			}
			if item.Type == "mcp_call" || item.Type == "mcp_list_tools" {
				return nil, fmt.Errorf("openai: retained MCP replay: %w", model.ErrToolExposureResetUnsafe)
			}
		}
	}
	return conversation.ResetHistory(ctx, messages)
}
