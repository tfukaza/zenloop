// Package wordid generates human-readable IDs unique within one generator's
// lifetime. IDs are identifiers, not security tokens.
package wordid

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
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

// BatchSize bounds reservations and the number of unused IDs retained by an allocator.
const BatchSize = 32

// Allocator assigns named identities. Implementations must permit concurrent calls.
// Identities are not secrets and must never be reused within the authority's lifetime.
type Allocator interface {
	Next(context.Context, string) (string, error)
}

var localGenerator Generator

type localAllocator struct{}

// Local returns the shared process-local authority. Counters do not survive restart.
func Local() Allocator { return localAllocator{} }
func (localAllocator) Next(ctx context.Context, prefix string) (string, error) {
	if ctx == nil {
		return "", errors.New("wordid: nil context")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ids, err := localGenerator.Reserve(1)
	if err != nil {
		return "", err
	}
	return Prefix(prefix, ids[0]), nil
}

// ReserveLocal reserves raw IDs from the same authority used by Local.
func ReserveLocal(ctx context.Context, count int) ([]string, error) {
	if ctx == nil {
		return nil, errors.New("wordid: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return localGenerator.Reserve(count)
}

type cachedAllocator struct {
	gate    chan struct{}
	reserve func(context.Context, int) ([]string, error)
	ids     []string
}

// NewAllocator caches batches from one authority. A failed or canceled reservation
// never falls back to another authority. Unused reservations are never returned.
// reserve must return exactly the requested number of distinct canonical IDs.
func NewAllocator(reserve func(context.Context, int) ([]string, error)) Allocator {
	return &cachedAllocator{gate: make(chan struct{}, 1), reserve: reserve}
}
func (a *cachedAllocator) Next(ctx context.Context, prefix string) (string, error) {
	if ctx == nil {
		return "", errors.New("wordid: nil context")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	select {
	case a.gate <- struct{}{}:
		defer func() { <-a.gate }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(a.ids) == 0 {
		if a.reserve == nil {
			return "", errors.New("wordid: missing reservation authority")
		}
		ids, err := a.reserve(ctx, BatchSize)
		if err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if len(ids) != BatchSize {
			return "", errors.New("wordid: invalid reservation size")
		}
		seen := make(map[string]bool, len(ids))
		for _, id := range ids {
			if !Valid(id) || seen[id] {
				return "", errors.New("wordid: invalid reserved identity")
			}
			seen[id] = true
		}
		a.ids = append([]string(nil), ids...)
	}
	id := a.ids[0]
	a.ids[0] = ""
	a.ids = a.ids[1:]
	return Prefix(prefix, id), nil
}

// Prefix adds a bounded, filesystem-safe name to a raw ID. ASCII letters are
// lowercased; underscores are retained, and other runs become dashes. Empty names
// use "id". Names are capped at 64 bytes before the generated identity is added.
func Prefix(prefix, id string) string {
	var b strings.Builder
	b.Grow(min(len(prefix), 64))
	separator := false
	for _, c := range prefix {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' {
			if separator && b.Len() > 0 && b.Len() < 64 {
				b.WriteByte('-')
			}
			separator = false
			if b.Len() >= 64 {
				break
			}
			b.WriteByte(byte(c))
		} else {
			separator = true
		}
		if b.Len() >= 64 {
			break
		}
	}
	name := strings.Trim(b.String(), "-_")
	if name == "" {
		name = "id"
	}
	return name + "-" + id
}

// Valid reports whether id is an unprefixed ID from the current vocabulary.
func Valid(id string) bool {
	i := strings.LastIndexByte(id, '-')
	if i < 0 || !validBase(id[:i]) {
		return false
	}
	n, err := strconv.ParseUint(id[i+1:], 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == id[i+1:]
}
func validBase(base string) bool {
	parts := strings.Split(base, "-")
	if len(parts) != 3 {
		return false
	}
	for i, list := range [][]string{adjectives[:], colors[:], animals[:]} {
		found := false
		for _, word := range list {
			if parts[i] == word {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// NewGenerator restores a fresh authority from persisted per-triple counters.
// The input is copied. It must not be used to fork an existing authority.
func NewGenerator(counts map[string]uint64) (*Generator, error) {
	g := &Generator{counts: make(map[string]uint64, len(counts))}
	for base, n := range counts {
		if !validBase(base) || n == 0 {
			return nil, fmt.Errorf("wordid: invalid persisted counter %q", base)
		}
		g.counts[base] = n
	}
	return g, nil
}

var adjectives = [...]string{
	"able", "agile", "bold", "brave", "bright", "brisk", "calm", "clever",
	"cozy", "eager", "fair", "gentle", "glad", "grand", "happy", "jolly",
	"keen", "kind", "lively", "lucky", "merry", "mild", "neat", "noble",
	"quiet", "rapid", "sharp", "shy", "smart", "steady", "swift", "warm",
}

var colors = [...]string{
	"amber", "aqua", "black", "blue", "brown", "coral", "cyan", "gold",
	"gray", "green", "ivory", "pink", "plum", "red", "teal", "white",
}

var animals = [...]string{
	"ant", "badger", "bear", "bee", "bison", "cat", "crab", "crow",
	"deer", "dove", "duck", "eagle", "elk", "finch", "fox", "frog",
	"gecko", "hare", "hawk", "heron", "horse", "ibis", "koala", "lark",
	"lynx", "mink", "mole", "mouse", "newt", "otter", "owl", "panda",
}
