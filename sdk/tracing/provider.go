package tracing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"sync"
	"time"
)

// Config transfers processor lifecycle ownership to a provider.
type Config struct {
	Content    ContentConfig
	Processors []Processor
	Logger     *slog.Logger
}

// Provider owns processors. Sessions borrow it; close sessions and finish
// ForceFlush calls before Shutdown. Concurrent Shutdown calls are safe.
// After shutdown begins, lifecycle calls are disabled and ForceFlush waits for
// shutdown and returns its result without invoking processors again.
type Provider struct {
	content    ContentConfig
	processors []Processor
	bridge     ContextBridge
	logger     *slog.Logger
	mu         sync.Mutex
	closed     bool
	once       sync.Once
	done       chan struct{}
	err        error
}

// NewProvider snapshots configuration and permits at most one context bridge.
func NewProvider(c Config) (*Provider, error) {
	if c.Content.MaxBytesPerField < 0 || c.Content.MaxBytesPerField > maxContentFieldBytes || c.Content.MaxBytesPerRecord < 0 || c.Content.MaxBytesPerRecord > maxContentRecordBytes {
		return nil, fmt.Errorf("tracing content limits must be within %d bytes per field and %d bytes per record", maxContentFieldBytes, maxContentRecordBytes)
	}
	if c.Content.MaxBytesPerField == 0 {
		c.Content.MaxBytesPerField = maxContentFieldBytes
	}
	if c.Content.MaxBytesPerRecord == 0 {
		c.Content.MaxBytesPerRecord = maxContentRecordBytes
	}
	p := &Provider{content: c.Content, processors: append([]Processor(nil), c.Processors...), logger: c.Logger, done: make(chan struct{})}
	if p.logger == nil {
		p.logger = slog.Default()
	}
	for _, v := range p.processors {
		if v == nil || reflect.ValueOf(v).Kind() == reflect.Pointer && reflect.ValueOf(v).IsNil() {
			return nil, fmt.Errorf("nil tracing processor")
		}
		if b, ok := v.(ContextBridge); ok {
			if p.bridge != nil {
				return nil, fmt.Errorf("multiple tracing context bridges")
			}
			p.bridge = b
		}
	}
	return p, nil
}

func (p *Provider) enabled() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.closed
}

func (p *Provider) invoke(f func() error) (err error) {
	defer func() {
		if recover() != nil {
			p.logger.Error("tracing processor callback failed")
			err = errors.New("tracing processor callback panicked")
		}
	}()
	return f()
}

func (p *Provider) dispatch(f func(Processor)) {
	if !p.enabled() {
		return
	}
	for _, v := range p.processors {
		_ = p.invoke(func() error { f(v); return nil })
	}
}

// Emit publishes a diagnostic event. Payload maps are independently copied for each processor.
func (p *Provider) Emit(ctx context.Context, e Event) {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	e.Context = Context(ctx)
	p.dispatch(func(v Processor) {
		c := e
		c.Attributes = maps.Clone(e.Attributes)
		p.limitContent(c.Attributes)
		c.Measurements = maps.Clone(e.Measurements)
		v.OnEvent(ctx, c)
	})
}

// ForceFlush drains completed records without ending active operations.
func (p *Provider) ForceFlush(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if !p.enabled() {
		return p.shutdownResult(ctx)
	}
	var result error
	for _, v := range p.processors {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		result = errors.Join(result, p.invoke(func() error { return v.ForceFlush(ctx) }))
	}
	return result
}

// Shutdown shuts owned processors down once. ctx bounds waiting as well as processor cleanup.
func (p *Provider) Shutdown(ctx context.Context) error {
	if p == nil {
		return nil
	}
	p.once.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
		go func() {
			defer close(p.done)
			for _, v := range p.processors {
				p.err = errors.Join(p.err, p.invoke(func() error { return v.Shutdown(ctx) }))
			}
		}()
	})
	return p.shutdownResult(ctx)
}

func (p *Provider) shutdownResult(ctx context.Context) error {
	select {
	case <-p.done:
		return p.err
	case <-ctx.Done():
		return ctx.Err()
	}
}
