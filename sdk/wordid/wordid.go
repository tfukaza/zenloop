// Package wordid generates human-readable IDs unique within one generator's
// lifetime. IDs are identifiers, not security tokens.
package wordid

import (
	"errors"
	"math/rand/v2"
	"strconv"
	"sync"
)

// Generator produces adjective-color-animal-number IDs such as calm-blue-otter-1.
// Each word triple has its own counter starting at 1. The zero value is ready to
// use and methods are safe for concurrent calls. A Generator must not be copied
// after first use; share its pointer among callers in the same session.
// Separate generators may produce identical IDs. Counters are kept only in memory.
type Generator struct {
	mu     sync.Mutex
	counts map[string]uint64
}

// Next selects three random words and appends the next number for that triple.
// It panics if the selected triple's uint64 counter is exhausted, before any ID
// can be reused. Random sequences are not stable. Persistent authorities must version their
// store when changing the word vocabulary.
func (g *Generator) Next() string {
	return g.next(randomBase())
}

func (g *Generator) next(base string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts == nil {
		g.counts = make(map[string]uint64)
	}
	count := g.counts[base]
	if count == ^uint64(0) {
		panic("wordid: counter exhausted")
	}
	count++
	g.counts[base] = count
	return base + "-" + strconv.FormatUint(count, 10)
}

func randomBase() string {
	return adjectives[rand.IntN(len(adjectives))] + "-" + colors[rand.IntN(len(colors))] + "-" + animals[rand.IntN(len(animals))]
}

// Reserve allocates up to BatchSize raw identities. Exhaustion returns an error;
// IDs consumed before an error are discarded rather than returned or reused.
func (g *Generator) Reserve(count int) ([]string, error) {
	if count < 1 || count > BatchSize {
		return nil, errors.New("wordid: reservation count outside supported range")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts == nil {
		g.counts = make(map[string]uint64)
	}
	ids := make([]string, count)
	for i := range ids {
		base := randomBase()
		n := g.counts[base]
		if n == ^uint64(0) {
			return nil, errors.New("wordid: counter exhausted")
		}
		n++
		g.counts[base] = n
		ids[i] = base + "-" + strconv.FormatUint(n, 10)
	}
	return ids, nil
}
