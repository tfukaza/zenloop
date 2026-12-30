package toolworker

import (
	"fmt"
	"time"
)

const maxPayloadBytes = 1 << 20

const transportBytes = 4 << 20

// Limits bounds worker resource use. Zero fields select four concurrent calls,
// 4096 accepted executions per session, and two minutes per execution.
type Limits struct {
	MaxPayloadBytes         int
	MaxConcurrentExecutions int
	MaxExecutions           int
	ExecutionTimeout        time.Duration
}

func (l Limits) resolve() (Limits, error) {
	var err error
	l.MaxPayloadBytes, err = payloadLimit(l.MaxPayloadBytes)
	if err != nil {
		return l, err
	}
	if l.MaxConcurrentExecutions == 0 {
		l.MaxConcurrentExecutions = 4
	}
	if l.MaxExecutions == 0 {
		l.MaxExecutions = 4096
	}
	if l.ExecutionTimeout == 0 {
		l.ExecutionTimeout = 2 * time.Minute
	}
	if l.MaxConcurrentExecutions < 1 || l.MaxExecutions < 1 || l.ExecutionTimeout < 0 {
		return l, fmt.Errorf("worker limits must be positive")
	}
	return l, nil
}

func payloadLimit(n int) (int, error) {
	if n == 0 {
		n = maxPayloadBytes
	}
	if n < 1 || n > (1<<31)-1-(64<<10) {
		return 0, fmt.Errorf("invalid worker payload limit")
	}
	return n, nil
}

func frameLimit(n int) int { return max(transportBytes, n+(64<<10)) }
