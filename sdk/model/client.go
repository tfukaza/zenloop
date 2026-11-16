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

// Client binds immutable model settings to a reusable provider connection.
// Implementations must permit concurrent binding and generation without I/O at binding.
type Client interface {
	ProviderID() string
	BindModel(Config) (Model, error)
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

// Select binds typed configuration without retrieving credentials or performing inference.
func (s *ClientSet) Select(name string, config Config) (Model, error) {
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
	bound, err := client.BindModel(config)
	if err != nil {
		return nil, err
	}
	if nilValue(bound) {
		return nil, fmt.Errorf("client %q returned a nil model", name)
	}
	binding := &clientModel{Model: bound, clients: s}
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
	clients *ClientSet
}

func (m *clientModel) InputContextWindow() int64 {
	if v, ok := m.Model.(InputContextWindow); ok {
		return v.InputContextWindow()
	}
	return 0
}
func (m *clientModel) CountInputTokens(ctx context.Context, r Request) (TokenCount, error) {
	if v, ok := m.Model.(InputTokenCounter); ok {
		return v.CountInputTokens(ctx, r)
	}
	return TokenCount{}, ErrTokenCountingUnsupported
}

type resetClientModel struct {
	*clientModel
	resetter ContextResetter
}

func (m *resetClientModel) ResetContext(ctx context.Context, messages []Message) ([]Message, error) {
	return m.resetter.ResetContext(ctx, messages)
}
