// Package anthropic adapts Claude's Messages API using direct HTTP requests.
package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/conversation"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

const (
	providerID      = "anthropic"
	officialBaseURL = "https://api.anthropic.com"
	toolSearchName  = "tool_search_tool_regex"
)

var nativeContent = conversation.PartEncoder{TextType: "text", Image: func(mimeType, data string) map[string]any {
	return map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": mimeType, "data": data}}
}}

// ModelConfig selects typed generation settings, separate from connection credentials.
type ModelConfig struct {
	// Effort selects the provider-native effort or level. Empty uses the provider default.
	Effort string
	// InputContextWindowTokens overrides usable input metadata. Zero discovers
	// official-model limits on demand. Custom routes need an override.
	InputContextWindowTokens int64
	Model                    string
	MaxOutputTokens          int
	Options                  Options
	Discovery                model.ToolDiscoveryMode
}

// Model is a stateless, concurrent-safe Claude adapter.
type Model struct {
	discovery             model.ToolDiscoveryMode
	hybridSearch          bool
	inputWindow           *conversation.InputWindow
	client                wire.HTTP
	name                  string
	strictTools           bool
	maxTokens             int
	options               map[string]json.RawMessage
	countOptions          map[string]json.RawMessage
	cacheControl          json.RawMessage
	midConversationSystem bool
	nativeToolLoading     bool
	hostedDiscovery       bool
	direct                bool
}

// SelectModel validates and snapshots typed model settings without I/O.
func (c *Client) SelectModel(config model.Config) (model.Model, error) {
	cfg, ok := config.(ModelConfig)
	if !ok {
		return nil, fmt.Errorf("anthropic: invalid model configuration %T", config)
	}
	return c.bind(cfg)
}

func (c *Client) bind(cfg ModelConfig) (*Model, error) {
	maxTokens, err := conversation.ValidateModelConfig(cfg.InputContextWindowTokens, cfg.Model, cfg.MaxOutputTokens)
	if err != nil {
		return nil, fmt.Errorf("anthropic: %w", err)
	}
	fields, err := cfg.Options.freeze(maxTokens)
	if err != nil {
		return nil, fmt.Errorf("anthropic: %w", err)
	}
	if err := wire.MergeStringOption(fields, cfg.Effort, "output_config", "effort"); err != nil {
		return nil, err
	}
	transport := c.transport()
	direct := transport.Connection.Gateway == nil && strings.TrimRight(transport.BaseURL, "/") == officialBaseURL
	supportsDiscovery := direct && cfg.Model == "claude-sonnet-5-5"
	hostedDiscovery := cfg.Discovery == model.ToolDiscoveryProvider || cfg.Discovery == "" && supportsDiscovery
	switch cfg.Discovery {
	case "", model.ToolDiscoveryClient:
	case model.ToolDiscoveryHybrid:
		if !direct || !supportsHybridSearch(cfg.Model) {
			return nil, fmt.Errorf("anthropic: hybrid tool discovery requires a supported direct Claude model")
		}
	case model.ToolDiscoveryProvider:
		if !supportsDiscovery {
			return nil, fmt.Errorf("anthropic: provider tool discovery requires direct claude-sonnet-5-5")
		}
	default:
		return nil, fmt.Errorf("anthropic: unknown discovery mode %q", cfg.Discovery)
	}
	hybridSearch := cfg.Discovery == model.ToolDiscoveryHybrid
	nativeToolLoading := cfg.Options.NativeToolLoading && supportsDiscovery && !hybridSearch
	betas := append([]string(nil), cfg.Options.Betas...)
	if nativeToolLoading && !slices.Contains(betas, "inline-tools-2026-09-15") {
		betas = append(betas, "inline-tools-2026-09-15")
	}
	var thinking ThinkingOptions
	if data := fields["thinking"]; data != nil {
		_ = json.Unmarshal(data, &thinking)
	}
	if thinking.Display == "updates" {
		betas = append(betas, "thinking-display-updates-2026-08-18")
	}
	if thinking.BlockBinding != nil {
		betas = append(betas, "thinking-binding-controls-2026-08-01")
	}
	if len(betas) > 0 {
		transport.Headers.Set("Anthropic-Beta", strings.Join(betas, ","))
	}
	cacheControl := fields["cache_control"]
	delete(fields, "cache_control")
	countOptions := make(map[string]json.RawMessage)
	for _, key := range []string{"thinking", "tool_choice", "output_config", "system"} {
		if value, ok := fields[key]; ok {
			countOptions[key] = value
		}
	}
	window := conversation.NewInputWindow(cfg.InputContextWindowTokens, maxTokens, transport.BaseURL, officialBaseURL, transport.Connection.Gateway != nil, cfg.Model, c.ModelInfo)
	return &Model{discovery: cfg.Discovery, hybridSearch: hybridSearch,
		inputWindow:           window,
		client:                transport,
		name:                  cfg.Model,
		strictTools:           cfg.Options.StrictTools != nil && *cfg.Options.StrictTools,
		maxTokens:             maxTokens,
		options:               fields,
		countOptions:          countOptions,
		cacheControl:          cacheControl,
		midConversationSystem: direct && supportsMidConversationSystem(cfg.Model),
		nativeToolLoading:     nativeToolLoading,
		hostedDiscovery:       hostedDiscovery,
		direct:                direct,
	}, nil
}

func supportsHybridSearch(id string) bool {
	for _, family := range []string{"claude-opus-", "claude-sonnet-", "claude-haiku-"} {
		version, ok := strings.CutPrefix(id, family)
		if ok {
			major, rest, _ := strings.Cut(version, "-")
			minor, _, _ := strings.Cut(rest, "-")
			generation, _ := strconv.Atoi(major)
			revision, _ := strconv.Atoi(minor)
			return generation >= 5 || generation == 4 && revision >= 5
		}
	}
	return strings.HasPrefix(id, "claude-fable-5") || strings.HasPrefix(id, "claude-mythos-5")
}

// ModelID returns the configured model identifier without performing I/O.
func (m *Model) ModelID() string { return m.name }

// ToolLoadingCapabilities describes the selected Messages tool protocol.
func (m *Model) ToolLoadingCapabilities() model.ToolLoadingCapabilities {
	return model.ToolLoadingCapabilities{
		InlineUpdates: m.nativeToolLoading,
		HybridSearch:  m.hybridSearch,
	}
}

// ToolHooks supplies placement rules for the selected Messages tool protocol.
func (m *Model) ToolHooks() model.ToolHooks {
	hooks := model.ToolHooks{
		Discovery: m.discovery,
		ValidateToolSession: func() (model.ToolSessionBinding, error) {
			return model.ToolSessionBinding{Key: "anthropic client tool search", Value: fmt.Sprint(m.hybridSearch)}, nil
		},
		HostedDeferredSearch: func() bool { return m.hostedDiscovery },
		ValidateProviderMCP:  m.validateProviderMCP,
	}
	if m.hybridSearch {
		hooks.ProjectToolRequest = conversation.HybridTools
	}
	if m.nativeToolLoading || m.hostedDiscovery {
		hooks.ProjectToolRequest = m.projectToolRequest
	}
	return hooks
}

func (m *Model) projectToolRequest(ctx context.Context, req model.Request) (model.ToolRequestProjection, error) {
	if !m.nativeToolLoading {
		return conversation.ProjectToolPrefix(ctx, req, req.ToolUpdates().Len() > 0, m.ResetContext)
	}
	restart := false
	for _, update := range req.ToolUpdates().All() {
		if !canPlaceToolChange(req, update.BeforeMessage) {
			restart = true
			break
		}
	}
	return conversation.ProjectToolPrefix(ctx, req, restart, m.ResetContext)
}

func canPlaceToolChange(req model.Request, position int) bool {
	if position < 0 || position > req.Messages().Len()-req.RequestOnlyMessages().Len() {
		return false
	}
	left, right := position-1, position
	for left >= 0 && req.Messages().At(left).Role() == model.Developer {
		left--
	}
	for right < req.Messages().Len() && req.Messages().At(right).Role() == model.Developer {
		right++
	}
	return left >= 0 && (req.Messages().At(left).Role() == model.User || req.Messages().At(left).Role() == model.Tool) &&
		(right == req.Messages().Len() || req.Messages().At(right).Role() == model.Assistant)
}

// Generate sends the complete client-managed conversation in one Messages call.
func (m *Model) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	fields, persistentMessages, err := m.input(req)
	if err != nil {
		return model.Response{}, err
	}
	fields["max_tokens"] = m.maxTokens
	client := m.client
	if servers := req.ProviderMCP(); servers.Len() > 0 {
		if err := m.addProviderMCP(ctx, servers, fields, &client); err != nil {
			return model.Response{}, err
		}
	}
	m.applyPromptCache(fields, req.RequestOnlyMessages().Len() > 0, persistentMessages)
	body, err := client.Post(ctx, "v1/messages", fields, m.options)
	if err != nil {
		return model.Response{}, err
	}
	return m.response(body)
}

// CountInputTokens counts the complete native input without generating output.
func (m *Model) CountInputTokens(ctx context.Context, req model.Request) (model.TokenCount, error) {
	for _, server := range req.ProviderMCP().All() {
		if server.AllowedTools == nil || len(server.AllowedTools) > 0 {
			return model.TokenCount{}, model.ErrTokenCountingUnsupported
		}
	}
	fields, _, err := m.input(req)
	if err != nil {
		return model.TokenCount{}, err
	}
	body, err := m.client.Post(ctx, "v1/messages/count_tokens", fields, m.countOptions)
	if err != nil {
		return model.TokenCount{}, err
	}
	var raw struct {
		InputTokens json.RawMessage `json:"input_tokens"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return model.TokenCount{}, fmt.Errorf("anthropic: decode token count: %w", err)
	}
	count := wire.Counter(raw.InputTokens)
	if count == nil || *count < 0 {
		return model.TokenCount{}, fmt.Errorf("anthropic: counting response requires nonnegative input_tokens")
	}
	return model.TokenCount{Known: true, Tokens: *count, Provider: providerID, Model: m.name, Source: model.TokenSourceCountingEndpoint, Accuracy: model.TokenAccuracyEstimate}, nil
}

var _ model.Model = (*Model)(nil)
var _ model.InputTokenCounter = (*Model)(nil)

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
		Client: c.config.HTTPClient, Headers: http.Header{"Anthropic-Version": {"2026-10-21"}},
	}
}

// ConnectionConfig returns an owned connection snapshot without retrieving credentials.
func (c *Client) ConnectionConfig() provider.ConnectionConfig { return c.config.Connection.Clone() }

// ProviderID identifies the model adapter without reading credentials.
func (m *Model) ProviderID() string { return providerID }

// Options configures Messages requests. SelectModel snapshots all values.
type Options struct {
	Thinking      *ThinkingOptions `json:"thinking,omitempty" yaml:"thinking,omitempty"`
	OutputConfig  *OutputOptions   `json:"output_config,omitempty" yaml:"output_config,omitempty"`
	ToolChoice    *ToolChoice      `json:"tool_choice,omitempty" yaml:"tool_choice,omitempty"`
	Temperature   *float64         `json:"temperature,omitempty" yaml:"temperature,omitempty"`
	TopP          *float64         `json:"top_p,omitempty" yaml:"top_p,omitempty"`
	TopK          *int64           `json:"top_k,omitempty" yaml:"top_k,omitempty"`
	StopSequences []string         `json:"stop_sequences,omitempty" yaml:"stop_sequences,omitempty"`
	ServiceTier   string           `json:"service_tier,omitempty" yaml:"service_tier,omitempty"`
	// CacheControl overrides the default ephemeral five-minute cache. An omitted Type uses ephemeral.
	CacheControl *CacheOptions `json:"cache_control,omitempty" yaml:"cache_control,omitempty"`
	// DisablePromptCaching opts out of automatic prefix caching. It conflicts with CacheControl.
	DisablePromptCaching bool                       `json:"-" yaml:"disable_prompt_caching,omitempty"`
	StrictTools          *bool                      `json:"-" yaml:"strict_tools,omitempty"`
	NativeToolLoading    bool                       `json:"-" yaml:"native_tool_loading,omitempty"`
	Betas                []string                   `json:"-" yaml:"betas,omitempty"`
	ExtraBody            map[string]json.RawMessage `json:"-" yaml:"-"`
}
type ThinkingOptions struct {
	Type         string        `json:"type" yaml:"type,omitempty"`
	BudgetTokens *int64        `json:"budget_tokens,omitempty" yaml:"budget_tokens,omitempty"`
	Display      string        `json:"display,omitempty" yaml:"display,omitempty"`
	BlockBinding *BlockBinding `json:"block_binding,omitempty" yaml:"block_binding,omitempty"`
}
type BlockBinding struct {
	PrefixMismatchBehavior string `json:"prefix_mismatch_behavior" yaml:"prefix_mismatch_behavior,omitempty"`
}
type OutputOptions struct {
	Format *JSONFormat `json:"format,omitempty" yaml:"format,omitempty"`
}
type JSONFormat struct {
	Type   string         `json:"type" yaml:"type,omitempty"`
	Schema map[string]any `json:"schema" yaml:"schema,omitempty"`
}
type ToolChoice struct {
	Type                   string `json:"type" yaml:"type,omitempty"`
	Name                   string `json:"name,omitempty" yaml:"name,omitempty"`
	DisableParallelToolUse *bool  `json:"disable_parallel_tool_use,omitempty" yaml:"disable_parallel_tool_use,omitempty"`
}
type CacheOptions struct {
	Type string `json:"type" yaml:"type,omitempty"`
	TTL  string `json:"ttl,omitempty" yaml:"ttl,omitempty"`
}

func (o Options) freeze(max int) (map[string]json.RawMessage, error) {
	fields, err := wire.Options(o, o.ExtraBody, "model", "messages", "system", "tools", "max_tokens", "stream", "context_management", "container", "mcp_servers")
	if err != nil {
		return nil, err
	}
	if err := freezeCacheControl(fields, o.DisablePromptCaching); err != nil {
		return nil, err
	}
	// ExtraBody can supply nested options, so validate the merged request fields.
	var effective struct {
		Thinking   *ThinkingOptions `json:"thinking" yaml:"thinking,omitempty"`
		ToolChoice *ToolChoice      `json:"tool_choice" yaml:"tool_choice,omitempty"`
	}
	b, _ := json.Marshal(fields)
	if err := json.Unmarshal(b, &effective); err != nil {
		return nil, err
	}
	t := effective.Thinking
	if t != nil {
		if t.Type == "disabled" || t.Type == "between_tools" {
			if t.BudgetTokens != nil || t.Display != "" || t.BlockBinding != nil {
				return nil, fmt.Errorf("%s thinking accepts no budget, display or binding", t.Type)
			}
		}
		if t.Type == "adaptive" && t.BudgetTokens != nil {
			return nil, fmt.Errorf("adaptive thinking does not accept a budget")
		}
		if t.Type == "enabled" {
			if t.BudgetTokens == nil || *t.BudgetTokens < 1024 {
				return nil, fmt.Errorf("manual thinking requires budget_tokens >= 1024")
			}
			interleaved := false
			for _, b := range o.Betas {
				if b == "interleaved-thinking-2025-05-14" {
					interleaved = true
				}
			}
			if !interleaved && *t.BudgetTokens >= int64(max) {
				return nil, fmt.Errorf("manual thinking budget must be below max output tokens")
			}
			if effective.ToolChoice != nil && effective.ToolChoice.Type != "auto" && effective.ToolChoice.Type != "none" {
				return nil, fmt.Errorf("manual thinking supports only auto or none tool choice")
			}
		}
	}
	if o.Temperature != nil && (*o.Temperature < 0 || *o.Temperature > 1) {
		return nil, fmt.Errorf("temperature must be between 0 and 1")
	}
	if o.TopP != nil && (*o.TopP < 0 || *o.TopP > 1) {
		return nil, fmt.Errorf("top_p must be between 0 and 1")
	}
	if o.TopK != nil && *o.TopK < 0 {
		return nil, fmt.Errorf("top_k must be nonnegative")
	}
	return fields, nil
}

func freezeCacheControl(fields map[string]json.RawMessage, disabled bool) error {
	raw, exists := fields["cache_control"]
	if disabled {
		if exists {
			return fmt.Errorf("disable_prompt_caching conflicts with cache_control")
		}
		return nil
	}
	if !exists {
		fields["cache_control"] = json.RawMessage(`{"type":"ephemeral"}`)
		return nil
	}
	var options map[string]json.RawMessage
	if err := json.Unmarshal(raw, &options); err != nil || options == nil {
		return fmt.Errorf("cache_control must be an object")
	}
	for _, key := range []string{"type", "ttl"} {
		if value, ok := options[key]; ok {
			var text string
			if bytes.Equal(value, []byte("null")) || json.Unmarshal(value, &text) != nil {
				return fmt.Errorf("cache_control.%s must be a string", key)
			}
		}
	}
	kind := wire.String(options["type"])
	if kind == "" {
		options["type"] = json.RawMessage(`"ephemeral"`)
	} else if kind != "ephemeral" {
		return fmt.Errorf("cache_control.type must be ephemeral")
	}
	ttl := wire.String(options["ttl"])
	if ttl != "" && ttl != "5m" && ttl != "1h" {
		return fmt.Errorf("cache_control.ttl must be 5m or 1h")
	}
	frozen, err := json.Marshal(options)
	if err != nil {
		return err
	}
	fields["cache_control"] = frozen
	return nil
}

type functionTool struct {
	Type          string                   `json:"type,omitempty"`
	Name          string                   `json:"name,omitempty"`
	Description   string                   `json:"description,omitempty"`
	InputSchema   any                      `json:"input_schema,omitempty"`
	Strict        bool                     `json:"strict,omitempty"`
	Deferred      bool                     `json:"defer_loading,omitempty"`
	CacheControl  json.RawMessage          `json:"cache_control,omitempty"`
	MCPServerName string                   `json:"mcp_server_name,omitempty"`
	DefaultConfig *mcpToolConfig           `json:"default_config,omitempty"`
	Configs       map[string]mcpToolConfig `json:"configs,omitempty"`
}

func (m *Model) function(d model.ToolDefinition) functionTool {
	parameters := conversation.ToolParameters(d.Parameters(), m.strictTools)
	if parameters == nil {
		// Only server-defined tools omit input_schema.
		parameters = json.RawMessage("null")
	}
	return functionTool{Name: d.Name(), Description: d.Description(),
		InputSchema: parameters, Strict: m.strictTools,
		Deferred: (m.hostedDiscovery || m.hybridSearch) && d.Deferred()}
}

// input builds generation and counting input without intermediate JSON encoding.
func (m *Model) input(req model.Request) (map[string]any, int, error) {
	if err := conversation.ValidateImages(m, req); err != nil {
		return nil, 0, err
	}

	compatible := func(native model.Replay) bool {
		return native.Provider() == providerID && native.Model() == m.name && native.Endpoint() == m.client.BaseURL
	}
	history, err := conversation.PortableHistory(req.Messages(), compatible)
	if err != nil {
		return nil, 0, fmt.Errorf("anthropic: %w", err)
	}

	var catalog map[string]model.ToolDefinition
	var baseline map[string]bool
	if m.hybridSearch {
		catalog = conversation.ToolCatalog(req)
		baseline = conversation.BaselineSearchMatches(req, catalog)
	}
	fields := map[string]any{"model": m.name}
	if !req.PreparedSystemPrompt().Empty() {
		fields["system"] = []any{map[string]any{"type": "text", "text": req.PreparedSystemPrompt()}}
	}
	messages := make([]any, 0, req.Messages().Len())
	persistentBoundary := req.Messages().Len() - req.RequestOnlyMessages().Len()
	persistentMessages := 0
	developerMessages := false
	updates := req.ToolUpdates()
	if !m.nativeToolLoading {
		updates = model.List[model.ToolUpdate]{}
	}
	nextUpdate := 0
	for i := 0; i <= len(history); i++ {
		for nextUpdate < updates.Len() && updates.At(nextUpdate).BeforeMessage == i {
			update := updates.At(nextUpdate)
			nextUpdate++
			if i > persistentBoundary {
				return nil, 0, fmt.Errorf("anthropic: inline tool update falls in temporary context")
			}
			blocks := m.toolChangeBlocks(update)
			if len(blocks) > 0 {
				messages = append(messages, map[string]any{"role": "developer", "content": blocks})
				persistentMessages = len(messages)
				developerMessages = true
			}
		}
		if i == len(history) {
			break
		}
		msg := history[i]
		switch msg.Role() {
		case model.User:
			content := []any{map[string]any{"type": "text", "text": msg.PreparedText()}}
			if conversation.HasImages(msg.Content()) {
				content = nativeContent.Parts(msg.Content())
			}
			messages = append(messages, map[string]any{"role": "user", "content": content})
		case model.Developer:
			role := "user"
			if m.midConversationSystem {
				role = "developer"
				developerMessages = true
			}
			messages = append(messages, map[string]any{"role": role, "content": []any{map[string]any{"type": "text", "text": msg.PreparedText()}}})
		case model.Assistant:
			if native := msg.Replay(); compatible(native) {
				blocks := make([]any, 0, native.Blocks().Len())
				for _, block := range native.Blocks().All() {
					blocks = append(blocks, block)
				}
				messages = append(messages, map[string]any{"role": "assistant", "content": blocks})
			} else {
				var blocks []any
				if !msg.PreparedText().Empty() {
					blocks = append(blocks, map[string]any{"type": "text", "text": msg.PreparedText()})
				}
				for _, call := range msg.ToolCalls().All() {
					blocks = append(blocks, map[string]any{"type": "tool_use", "id": conversation.CallID(call), "name": call.Name(), "input": call.Arguments()})
				}
				if len(blocks) > 0 {
					messages = append(messages, map[string]any{"role": "assistant", "content": blocks})
				}
			}
		case model.Tool:
			blocks := make([]any, 0, msg.ToolResults().Len())
			for _, r := range msg.ToolResults().All() {
				content := []any{map[string]any{"type": "text", "text": r.PreparedEnvelope()}}
				if m.hybridSearch && r.Name() == model.ToolSearchName && !r.HasError() {
					matches := conversation.SearchMatches(r, catalog)
					if len(matches) > 0 {
						content = make([]any, 0, len(matches))
						for _, match := range matches {
							content = append(content, map[string]any{"type": "tool_reference", "tool_name": match.Name()})
						}
					} else {
						content = []any{map[string]any{"type": "text", "text": "No matching tools."}}
					}
				} else if conversation.HasImages(r.Content()) {
					content = nativeContent.ToolResultParts(r)
				}
				blocks = append(blocks, map[string]any{"type": "tool_result", "tool_use_id": conversation.ResultID(r), "content": content, "is_error": r.HasError()})
			}
			messages = append(messages, map[string]any{"role": "user", "content": blocks})
		default:
			return nil, 0, fmt.Errorf("anthropic: unsupported history role %q", msg.Role())
		}
		if i < persistentBoundary {
			persistentMessages = len(messages)
		}
	}
	if nextUpdate < updates.Len() {
		return nil, 0, fmt.Errorf("anthropic: invalid inline tool update position")
	}
	if developerMessages {
		if err := projectDeveloperMessages(messages); err != nil {
			return nil, 0, err
		}
	}
	if len(messages) > 0 {
		fields["messages"] = messages
	}
	definitions := req.ActiveTools()
	if m.nativeToolLoading {
		definitions = req.Tools()
	}
	tools := make([]functionTool, 0, definitions.Len()+1)
	var descriptions map[string]string
	if m.hostedDiscovery {
		descriptions = req.DeferredNamespaceDescriptions()
	}
	for _, d := range definitions.All() {
		entry := m.function(d)
		if baseline[d.Name()] {
			entry.Deferred = false
		}
		if d.Deferred() {
			entry.Description += descriptions[d.Name()]
		}
		tools = append(tools, entry)
	}
	if m.hostedDiscovery {
		tools = append(tools, functionTool{Type: toolSearchName + "_20251119", Name: toolSearchName})
	}
	if len(tools) > 0 {
		fields["tools"] = tools
	}
	return fields, persistentMessages, nil
}

func (m *Model) toolChangeBlocks(update model.ToolUpdate) []any {
	blocks := make([]any, 0, update.Added.Len()+update.Removed.Len())
	for _, name := range update.Removed.All() {
		blocks = append(blocks, map[string]any{"type": "tool_removal",
			"tool": map[string]any{"type": "tool_reference", "name": name}})
	}
	for _, definition := range update.Added.All() {
		blocks = append(blocks, map[string]any{"type": "tool_addition",
			"tool": map[string]any{"type": "tool_definition", "definition": m.function(definition)}})
	}
	return blocks
}

// supportsMidConversationSystem follows the Claude Messages placement docs.
func supportsMidConversationSystem(id string) bool {
	switch conversation.ModelAlias(id) {
	case "claude-fable-5", "claude-fable-5-1", "claude-fable-5-2",
		"claude-mythos-5", "claude-mythos-5-1", "claude-mythos-5-2",
		"claude-opus-4-8", "claude-opus-5", "claude-opus-5-5",
		"claude-sonnet-5-5", "claude-haiku-5-5":
		return true
	default:
		return false
	}
}

// Consecutive system messages share a placement rule. Keep their positions so
// request-only messages stay after retained input and tool exchanges stay intact.
func projectDeveloperMessages(messages []any) error {
	roleAt := func(index int) string { return messages[index].(map[string]any)["role"].(string) }
	for start := 0; start < len(messages); {
		if roleAt(start) != "developer" {
			start++
			continue
		}
		end := start + 1
		for end < len(messages) && roleAt(end) == "developer" {
			end++
		}
		role := "user"
		afterUser := false
		if start > 0 && (end == len(messages) || roleAt(end) == "assistant") {
			previous := messages[start-1].(map[string]any)
			afterUser = previous["role"] == "user"
			if afterUser || endsWithServerToolResult(previous) {
				role = "system"
			}
		}
		for _, message := range messages[start:end] {
			entry := message.(map[string]any)
			if !afterUser {
				for _, block := range entry["content"].([]any) {
					kind := block.(map[string]any)["type"]
					if kind == "tool_addition" || kind == "tool_removal" {
						return fmt.Errorf("anthropic: inline tool changes must follow a user or tool-result turn and precede an assistant turn")
					}
				}
			}
			entry["role"] = role
		}
		start = end
	}
	return nil
}

func endsWithServerToolResult(message map[string]any) bool {
	if message["role"] != "assistant" {
		return false
	}
	blocks := message["content"].([]any)
	if len(blocks) == 0 {
		return false
	}
	last, ok := blocks[len(blocks)-1].(model.JSON)
	if !ok {
		return false
	}
	var block struct{ Type string }
	return last.Decode(&block) == nil && strings.HasSuffix(block.Type, "_tool_result")
}

// ImageInputFormats reports image formats supported by this adapter.
func (m *Model) ImageInputFormats() []string {
	return model.ImageFormats()
}

// applyPromptCache annotates request-owned transport values only. Temporary
// notices stay outside the cached prefix; counting never calls this method.
func (m *Model) applyPromptCache(fields map[string]any, hasTemporary bool, persistentMessages int) {
	if len(m.cacheControl) == 0 {
		return
	}
	if !hasTemporary {
		fields["cache_control"] = m.cacheControl
		return
	}
	messages, _ := fields["messages"].([]any)
	for i := persistentMessages - 1; i >= 0; i-- {
		blocks := messages[i].(map[string]any)["content"].([]any)
		if markCacheBlock(blocks, m.cacheControl) {
			return
		}
	}
	if system, ok := fields["system"].([]any); ok && markCacheBlock(system, m.cacheControl) {
		return
	}
	if tools, ok := fields["tools"].([]functionTool); ok && len(tools) > 0 {
		for i := len(tools) - 1; i >= 0; i-- {
			if !tools[i].Deferred && (tools[i].DefaultConfig == nil || !tools[i].DefaultConfig.Deferred) {
				tools[i].CacheControl = m.cacheControl
				break
			}
		}
	}
}

func markCacheBlock(blocks []any, control json.RawMessage) bool {
	for i := len(blocks) - 1; i >= 0; i-- {
		switch block := blocks[i].(type) {
		case map[string]any:
			kind, _ := block["type"].(string)
			eligible := kind == "tool_use" || kind == "tool_result"
			if kind == "text" {
				text, ok := block["text"].(model.PreparedText)
				eligible = ok && !text.Empty()
			}
			if eligible {
				block["cache_control"] = control
				return true
			}
		case model.JSON:
			var fields map[string]json.RawMessage
			if block.Decode(&fields) != nil {
				continue
			}
			kind := wire.String(fields["type"])
			eligible := kind == "tool_use" || kind == "tool_result" || kind == "text" && wire.String(fields["text"]) != ""
			if eligible {
				fields["cache_control"] = control
				blocks[i] = fields
				return true
			}
		}
	}
	return false
}

type responseContent struct {
	Type        string          `json:"type"`
	Text        string          `json:"text"`
	Thinking    string          `json:"thinking"`
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	ToolsetName string          `json:"toolset_name"`
	Input       json.RawMessage `json:"input"`
	ToolUseID   string          `json:"tool_use_id"`
	Content     json.RawMessage `json:"content"`
}

func (m *Model) response(body []byte) (out model.Response, responseErr error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return model.Response{}, fmt.Errorf("anthropic: decode response: %w", err)
	}
	if fields == nil {
		return model.Response{}, fmt.Errorf("anthropic: missing response")
	}
	var native []wire.ResponseBlock[responseContent]
	message := model.MessageInput{Role: model.Assistant}
	defer func() { out.Message = model.NewMessage(message) }()
	stop := wire.String(fields["stop_reason"])
	out = model.Response{Metadata: wire.Metadata(fields)}
	out.Metadata.StopReason = stop
	out.Metadata.InputTransformations = bytes.Clone(fields["input_transformations"])
	if content := fields["content"]; len(content) > 0 {
		if err := json.Unmarshal(content, &native); err != nil {
			return out, fmt.Errorf("anthropic: decode content: %w", err)
		}
	}
	blocks := make([]model.JSON, len(native))
	for i, raw := range native {
		blocks[i] = raw.Native
	}
	message.Replay = model.NewReplay(providerID, m.name, m.client.BaseURL, blocks)
	usage := wire.DecodeObject(fields["usage"])
	input := wire.Counter(usage["input_tokens"])
	read := wire.Counter(usage["cache_read_input_tokens"])
	write := wire.Counter(usage["cache_creation_input_tokens"])
	output := wire.Counter(usage["output_tokens"])
	if input != nil {
		out.Usage.InputTokens = *input
	}
	if read != nil {
		out.Usage.InputTokens += *read
	}
	if write != nil {
		out.Usage.InputTokens += *write
	}
	if output != nil {
		out.Usage.OutputTokens = *output
	}
	out.Usage.TotalTokens = out.Usage.InputTokens + out.Usage.OutputTokens
	out.Usage.CachedInputTokens = read
	out.Usage.CacheWriteTokens = write
	if input != nil && *input >= 0 && validCacheCount(usage["cache_read_input_tokens"], read) && validCacheCount(usage["cache_creation_input_tokens"], write) && out.Usage.InputTokens >= 0 {
		out.InputTokenCount = &model.TokenCount{Known: true, Tokens: out.Usage.InputTokens, Provider: providerID, Model: m.name, Source: model.TokenSourceReportedUsage, Accuracy: model.TokenAccuracyReported}
	}
	var text strings.Builder
	var searches map[string]bool
	for _, block := range native {
		projection := block.Projection
		if err := block.Err; err != nil {
			return out, fmt.Errorf("anthropic: decode content block: %w", err)
		}
		switch projection.Type {
		case "text":
			text.WriteString(projection.Text)
		case "tool_use":
			if projection.ToolsetName != "" {
				return out, fmt.Errorf("anthropic: toolsets are unsupported")
			}
			message.ToolCalls = append(message.ToolCalls, model.NewToolCall(model.ToolCallInput{ID: projection.ID, Name: projection.Name, Arguments: projection.Input}))
		case "thinking":
			if projection.Thinking != "" {
				message.Reasoning = append(message.Reasoning, projection.Thinking)
			}
		case "redacted_thinking", "mcp_tool_use", "mcp_tool_result":
		case "server_tool_use":
			if !m.hostedDiscovery || projection.Name != toolSearchName || projection.ID == "" {
				return out, fmt.Errorf("anthropic: unsupported server tool use %q", projection.Name)
			}
			if searches == nil {
				searches = make(map[string]bool)
			}
			searches[projection.ID] = true
		case "tool_search_tool_result":
			if !m.hostedDiscovery {
				return out, fmt.Errorf("anthropic: unsupported tool search result")
			}
			var searchResult struct {
				Type           string `json:"type"`
				ToolReferences []struct {
					Type string `json:"type"`
					Name string `json:"tool_name"`
				} `json:"tool_references"`
			}
			if len(projection.Content) > 0 {
				if err := json.Unmarshal(projection.Content, &searchResult); err != nil {
					return out, fmt.Errorf("anthropic: invalid tool search result: %w", err)
				}
			}
			if searches[projection.ToolUseID] && searchResult.Type == "tool_search_tool_search_result" {
				for _, reference := range searchResult.ToolReferences {
					if reference.Type == "tool_reference" && reference.Name != "" {
						out.LoadedTools = append(out.LoadedTools, reference.Name)
					}
				}
			}
			delete(searches, projection.ToolUseID)
		default:
			return out, fmt.Errorf("anthropic: unsupported content block %q", projection.Type)
		}
	}
	message.Text = text.String()
	switch stop {
	case "end_turn", "stop_sequence":
		out.StopReason = model.Complete
	case "pause_turn":
		out.StopReason = model.Continue
	case "tool_use":
		out.StopReason = model.ToolCalls
	case "max_tokens", "model_context_window_exceeded":
		out.StopReason = model.OutputLimit
	case "refusal":
		out.StopReason = model.Refusal
	default:
		return out, fmt.Errorf("anthropic: unsupported stop reason %q", stop)
	}
	return out, nil
}

func validCacheCount(raw json.RawMessage, count *int64) bool {
	return len(raw) == 0 || string(raw) == "null" || count != nil && *count >= 0
}

// ResetContext removes stale thinking from copied native content at an explicit
// prefix reset. Manual thinking cannot reset an active tool continuation.
func (m *Model) ResetContext(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var thinking struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(m.options["thinking"], &thinking)
	if thinking.Type == "enabled" {
		for _, message := range slices.Backward(messages) {
			if message.Role() == model.Developer || message.Role() == model.User {
				continue
			}
			if message.Role() == model.Tool {
				return nil, fmt.Errorf("anthropic: context reset during manual-thinking tool continuation: %w", model.ErrToolExposureResetUnsafe)
			}
			break
		}
	}
	out := slices.Clone(messages)
	for i, message := range out {
		message = message.WithoutReasoning()
		native := message.Replay()
		if native.Provider() != providerID {
			reset, err := conversation.ResetHistory(ctx, []model.Message{message})
			if err != nil {
				return nil, err
			}
			out[i] = reset[0]
			continue
		}
		blocks := make([]model.JSON, 0, native.Blocks().Len())
		for _, block := range native.Blocks().All() {
			var kind struct {
				Type string `json:"type"`
			}
			if err := block.Decode(&kind); err != nil {
				return nil, fmt.Errorf("anthropic: invalid retained content")
			}
			if kind.Type != "thinking" && kind.Type != "redacted_thinking" &&
				kind.Type != "server_tool_use" && kind.Type != "tool_search_tool_result" {
				blocks = append(blocks, block)
			}
		}
		if len(blocks) == 0 {
			return nil, fmt.Errorf("anthropic: context reset leaves an empty retained assistant turn")
		}
		out[i] = message.WithReplay(model.NewReplay(native.Provider(), native.Model(), native.Endpoint(), blocks))
	}

	return out, nil
}
