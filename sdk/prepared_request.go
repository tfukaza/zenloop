package sdk

import (
	"context"
	"fmt"
	"sync"

	"github.com/tfukaza/zenloop/sdk/model"
)

// ErrTokenCountingUnsupported means no native counter is available.
var ErrTokenCountingUnsupported = model.ErrTokenCountingUnsupported

// PreparedRequest owns a frozen request and its request-specific measurement cache.
// Opaque provider replay remains immutable. Do not copy a PreparedRequest.
type PreparedRequest struct {
	model   model.Model
	request model.Request
	mu      sync.Mutex
	count   model.TokenCount
	flight  *tokenCountFlight
}

type tokenCountFlight struct {
	done  chan struct{}
	count model.TokenCount
	err   error
}

// NewPreparedRequest binds an immutable request to its model without invoking it.
func NewPreparedRequest(m model.Model, req model.Request) (*PreparedRequest, error) {
	if m == nil {
		return nil, fmt.Errorf("model is required")
	}
	return &PreparedRequest{model: m, request: req}, nil
}

// Request returns the immutable request view without copying payloads.
func (p *PreparedRequest) Request() model.Request { return p.request }

// CachedTokenCount reads the cache without performing network I/O.
func (p *PreparedRequest) CachedTokenCount() model.TokenCount {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.count
}

// TokenCount uses a cached measurement or shares one native counting attempt.
// The initiating caller controls the attempt; other contexts control waiting only.
func (p *PreparedRequest) TokenCount(ctx context.Context) (model.TokenCount, error) {
	if ctx == nil {
		return model.TokenCount{}, errNilContext
	}
	if err := ctx.Err(); err != nil {
		return model.TokenCount{}, err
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
			return model.TokenCount{}, ctx.Err()
		case <-done.done:
		}
		return done.count, done.err
	}
	counter, ok := p.model.(model.InputTokenCounter)
	if !ok {
		p.mu.Unlock()
		return model.TokenCount{}, ErrTokenCountingUnsupported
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

// recordTokenCount associates explicitly reported input usage with this request.
func (p *PreparedRequest) recordTokenCount(count *model.TokenCount) {
	if count == nil || !count.Known || count.Tokens < 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.count = *count
}
