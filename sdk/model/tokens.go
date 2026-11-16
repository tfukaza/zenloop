package model

import (
	"context"
	"errors"
)

// ErrTokenCountingUnsupported means the model cannot count this request natively.
var ErrTokenCountingUnsupported = errors.New("input token counting is unsupported")

// TokenCount describes one complete request; Known distinguishes absence from zero.
type TokenCount struct {
	Known    bool   `json:"known"`
	Tokens   int64  `json:"tokens"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Source   string `json:"source,omitempty"`
	Accuracy string `json:"accuracy,omitempty"`
}

// InputTokenCounter is an optional model capability. Requests remain read-only.
type InputTokenCounter interface {
	CountInputTokens(context.Context, Request) (TokenCount, error)
}
