---
layout: ../../../../layouts/Docs.astro
title: "sdk/wordid API"
---

# sdk/wordid API


Import `github.com/tfukaza/zenloop/sdk/wordid`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/wordid)

```go
package wordid // import "github.com/tfukaza/zenloop/sdk/wordid"

Package wordid generates human-readable IDs unique within one generator's
lifetime. IDs are identifiers, not security tokens.

CONSTANTS

const BatchSize = 32
    BatchSize bounds reservations and the number of unused IDs retained by an
    allocator.


FUNCTIONS

func Prefix(prefix, id string) string
    Prefix adds a bounded, filesystem-safe name to a raw ID. ASCII letters are
    lowercased; underscores are retained, and other runs become dashes. Empty
    names use "id". Names are capped at 64 bytes before the generated identity
    is added.

func ReserveLocal(ctx context.Context, count int) ([]string, error)
    ReserveLocal reserves raw IDs from the same authority used by Local.

func Valid(id string) bool
    Valid reports whether id is an unprefixed ID from the current vocabulary.


TYPES

type Allocator interface {
	Next(context.Context, string) (string, error)
}
    Allocator assigns named identities. Implementations must permit concurrent
    calls. Identities are not secrets and must never be reused within the
    authority's lifetime.

func Local() Allocator
    Local returns the shared process-local authority. Counters do not survive
    restart.

func NewAllocator(reserve func(context.Context, int) ([]string, error)) Allocator
    NewAllocator caches batches from one authority. A failed or canceled
    reservation never falls back to another authority. Unused reservations are
    never returned. reserve must return exactly the requested number of distinct
    canonical IDs.

type Generator struct {
	// Has unexported fields.
}
    Generator produces adjective-color-animal-number IDs such as
    calm-blue-otter-1. Each word triple has its own counter starting at 1.
    The zero value is ready to use and methods are safe for concurrent calls.
    A Generator must not be copied after first use; share its pointer among
    callers in the same session. Separate generators may produce identical IDs.
    Counters are kept only in memory.

func NewGenerator(counts map[string]uint64) (*Generator, error)
    NewGenerator restores a fresh authority from persisted per-triple counters.
    The input is copied. It must not be used to fork an existing authority.

func (g *Generator) Next() string
    Next selects three random words and appends the next number for that triple.
    It panics if the selected triple's uint64 counter is exhausted, before any
    ID can be reused. Random sequences are not stable. Persistent authorities
    must version their store when changing the word vocabulary.

func (g *Generator) Reserve(count int) ([]string, error)
    Reserve allocates up to BatchSize raw identities. Exhaustion returns an
    error; IDs consumed before an error are discarded rather than returned or
    reused.
```
