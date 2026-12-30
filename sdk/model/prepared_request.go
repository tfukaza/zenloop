package model

import (
	"context"
	"fmt"
	"sync"
)

// PreparedRequest owns a frozen request and its request-specific measurement cache.
// Opaque provider replay remains immutable. Do not copy a PreparedRequest.
type PreparedRequest struct {
	model           Model
	request         Request
	restartedPrefix bool
	carriedTools    List[ToolDefinition]
	mu              sync.Mutex
	count           TokenCount
	flight          *tokenCountFlight
}

// PrepareRequest projects a request for its selected model and freezes the
// result for counting and generation.
func PrepareRequest(ctx context.Context, m Model, req Request, images bool) (*PreparedRequest, error) {
	if ctx == nil {
		return nil, fmt.Errorf("backend context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	projection := ToolRequestProjection{Request: req}
	if project := ToolHooksOf(m).ProjectToolRequest; project != nil {
		var err error
		projection, err = project(ctx, req)
		if err != nil {
			return nil, err
		}
	}
	projected, err := PrepareImageInput(m, projection.Request, images)
	if err != nil {
		return nil, err
	}
	prepared, err := NewPreparedRequest(m, projected)
	if err != nil {
		return nil, err
	}
	prepared.restartedPrefix, prepared.carriedTools = projection.RestartedPrefix, projection.CarriedTools
	return prepared, nil
}

// ToolPrefixRestart reports the selected provider's new prefix and carried exposures.
func (p *PreparedRequest) ToolPrefixRestart() (bool, List[ToolDefinition]) {
	return p.restartedPrefix, p.carriedTools
}

type tokenCountFlight struct {
	done  chan struct{}
	count TokenCount
	err   error
}

// NewPreparedRequest binds an immutable request to its model without invoking it.
func NewPreparedRequest(m Model, req Request) (*PreparedRequest, error) {
	if m == nil {
		return nil, fmt.Errorf("model is required")
	}
	return &PreparedRequest{model: m, request: req}, nil
}

// Request returns the immutable request view without copying payloads.
func (p *PreparedRequest) Request() Request { return p.request }

// CachedTokenCount reads the cache without performing network I/O.
func (p *PreparedRequest) CachedTokenCount() TokenCount {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.count
}

// TokenCount uses a cached measurement or shares one native counting attempt.
// The initiating caller controls the attempt; other contexts control waiting only.
func (p *PreparedRequest) TokenCount(ctx context.Context) (TokenCount, error) {
	if ctx == nil {
		return TokenCount{}, fmt.Errorf("backend context is required")
	}
	if err := ctx.Err(); err != nil {
		return TokenCount{}, err
	}
	p.mu.Lock()
	if p.count.Known {
		count := p.count
		p.mu.Unlock()
		return count, nil
	}
	if p.flight != nil {
		done := p.flight
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return TokenCount{}, ctx.Err()
		case <-done.done:
		}
		return done.count, done.err
	}
	counter, ok := p.model.(InputTokenCounter)
	if !ok {
		p.mu.Unlock()
		return TokenCount{}, ErrTokenCountingUnsupported
	}
	done := &tokenCountFlight{done: make(chan struct{})}
	p.flight = done
	p.mu.Unlock()
	count, err := counter.CountInputTokens(ctx, p.request)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil && count.Tokens < 0 {
		err = fmt.Errorf("negative input token count")
	}
	p.mu.Lock()
	if err == nil && count.Known && !p.count.Known {
		p.count = count
	}
	p.flight = nil
	if err == nil && p.count.Known {
		count = p.count
	}
	done.count, done.err = count, err
	close(done.done)
	p.mu.Unlock()
	return count, err
}

// RecordTokenCount associates explicitly reported input usage with this request.
func (p *PreparedRequest) RecordTokenCount(count *TokenCount) {
	if count == nil || !count.Known || count.Tokens < 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.count = *count
}
