package model

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"strings"
)

// Config supplies provider-specific model settings without authentication.
type Config interface{ ProviderID() string }

// Client selects immutable model settings to a reusable provider connection.
// Implementations must permit concurrent selection and generation without I/O at selection.
type Client interface {
	ProviderID() string
	SelectModel(Config) (Model, error)
}

// ClientSet is an immutable, case-sensitive registry of application-owned clients.
// A nil set behaves as an empty set. Clients remain shared; sessions do not close them.
type ClientSet struct{ clients map[string]Client }

// NewClientSet snapshots names and rejects blank names and nil clients.
func NewClientSet(clients map[string]Client) (*ClientSet, error) {
	for name, client := range clients {
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("client name must not be blank")
		}
		if nilValue(client) {
			return nil, fmt.Errorf("client %q is nil", name)
		}
	}
	return &ClientSet{clients: maps.Clone(clients)}, nil
}

// SelectModel selects typed configuration without retrieving credentials or performing inference.
func (s *ClientSet) SelectModel(name string, config Config) (Model, error) {
	if s == nil || s.clients[name] == nil {
		return nil, fmt.Errorf("client %q is not registered", name)
	}
	if nilValue(config) {
		return nil, fmt.Errorf("model configuration is required")
	}
	client := s.clients[name]
	if config.ProviderID() != client.ProviderID() {
		return nil, fmt.Errorf("client %q requires %s model configuration", name, client.ProviderID())
	}
	bound, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	if nilValue(bound) {
		return nil, fmt.Errorf("client %q returned a nil model", name)
	}
	binding := &clientModel{Model: bound, clients: s, identity: Identity{Client: name, Provider: client.ProviderID(), Model: bound.ModelID()}, toolHooks: ToolHooksOf(bound)}
	if resetter, ok := bound.(ContextResetter); ok {
		return &resetClientModel{clientModel: binding, resetter: resetter}, nil
	}
	return binding, nil
}

// All returns an owned map containing shared client references.
func (s *ClientSet) All() map[string]Client {
	if s == nil {
		return map[string]Client{}
	}
	return maps.Clone(s.clients)
}

func nilValue(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Func, reflect.Slice, reflect.Chan:
		return v.IsNil()
	}
	return false
}

// Owns reports whether a model was selected through this registry.
// It checks binding provenance, not an authorization or isolation boundary.
func (s *ClientSet) Owns(m Model) bool {
	if r, ok := m.(*resetClientModel); ok {
		m = r.clientModel
	}
	b, ok := m.(*clientModel)
	return s != nil && ok && b.clients == s
}

type clientModel struct {
	Model
	clients   *ClientSet
	identity  Identity
	toolHooks ToolHooks
}

func (m *clientModel) InputContextWindow(ctx context.Context) (int64, error) {
	if v, ok := m.Model.(InputContextWindow); ok {
		return v.InputContextWindow(ctx)
	}
	return 0, nil
}
func (m *clientModel) CountInputTokens(ctx context.Context, r Request) (TokenCount, error) {
	if v, ok := m.Model.(InputTokenCounter); ok {
		return v.CountInputTokens(ctx, r)
	}
	return TokenCount{}, ErrTokenCountingUnsupported
}

func (m *clientModel) PromotesRuntimeContext() bool {
	promoter, ok := m.Model.(RuntimeContextPromoter)
	return ok && promoter.PromotesRuntimeContext()
}

func (m *clientModel) ToolLoadingCapabilities() ToolLoadingCapabilities {
	return ToolLoadingCapabilitiesOf(m.Model)
}

func (m *clientModel) ToolHooks() ToolHooks { return m.toolHooks }

// ImageInputFormats forwards adapter format support through client bindings.
func (m *clientModel) ImageInputFormats() []string {
	if v, ok := m.Model.(ImageInput); ok {
		return v.ImageInputFormats()
	}
	return ImageFormats()
}

type resetClientModel struct {
	*clientModel
	resetter ContextResetter
}

func (m *resetClientModel) ResetContext(ctx context.Context, messages []Message) ([]Message, error) {
	return m.resetter.ResetContext(ctx, messages)
}

// Identity describes a selected model without connection or credential data.
type Identity struct{ Client, Provider, Model string }

// IdentityOf returns selection provenance when available; unknown providers stay empty.
func IdentityOf(m Model) Identity {
	if m == nil {
		return Identity{}
	}
	if r, ok := m.(*resetClientModel); ok {
		return r.identity
	}
	if c, ok := m.(*clientModel); ok {
		return c.identity
	}
	i := Identity{Model: m.ModelID()}
	if p, ok := m.(interface{ ProviderID() string }); ok {
		i.Provider = p.ProviderID()
	}
	return i
}
