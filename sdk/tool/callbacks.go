package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

// Callbacks configures a registered tool's description and execution hooks.
// BeforeCall gates valid invocations in order. AfterCall observes their
// validated results, including rejections. Hooks may run concurrently and
// must honor cancellation, return without waiting on their own invocation,
// and avoid panicking.
type Callbacks struct {
	Describe   DescriptionCallback
	BeforeCall []BeforeCallCallback
	AfterCall  []AfterCallCallback
}

// BeforeCallCallback validates a prepared invocation before side effects.
type BeforeCallCallback func(CallContext) error

// AfterCallCallback observes the outcome before publication.
type AfterCallCallback func(CallResultContext)

// CallContext contains owned business arguments and invocation identity.
// Agent can be nil for calls made without an SDK session.
type CallContext struct {
	context.Context
	Agent     *agentctx.Agent
	CallID    string
	ToolName  string
	WorkID    string
	Arguments json.RawMessage
}

// Clients returns the invoking agent's immutable provider client registry.
func (c CallContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// CallResultContext carries owned output and the normalized execution error.
// Invoked reports whether the tool implementation was called.
type CallResultContext struct {
	CallContext
	Result  Result
	Invoked bool
	Err     error
}

func (c Callbacks) clone() Callbacks {
	c.BeforeCall = slices.Clone(c.BeforeCall)
	c.AfterCall = slices.Clone(c.AfterCall)
	return c
}

func (c Callbacks) validate() error {
	for i, before := range c.BeforeCall {
		if before == nil {
			return fmt.Errorf("BeforeCall hook %d is nil", i)
		}
	}
	for i, after := range c.AfterCall {
		if after == nil {
			return fmt.Errorf("AfterCall hook %d is nil", i)
		}
	}
	return nil
}
