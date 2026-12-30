package wordid

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNextFormat(t *testing.T) {
	var g Generator
	pattern := regexp.MustCompile(`^[a-z]+-[a-z]+-[a-z]+-[1-9][0-9]*$`)
	for range 64 {
		id := g.Next()
		if !pattern.MatchString(id) {
			t.Fatalf("invalid ID: %q", id)
		}
		parts := strings.Split(id, "-")
		for i, words := range [][]string{adjectives[:], colors[:], animals[:]} {
			found := false
			for _, word := range words {
				found = found || parts[i] == word
			}
			if !found {
				t.Fatalf("word %q is outside category %d", parts[i], i)
			}
		}
	}
}

func TestRepeatedTriples(t *testing.T) {
	var g Generator
	for i := 1; i <= 12; i++ {
		want := fmt.Sprintf("calm-blue-otter-%d", i)
		if got := g.next("calm-blue-otter"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		if i == 6 {
			if got := g.next("quiet-red-fox"); got != "quiet-red-fox-1" {
				t.Fatalf("independent triple: %q", got)
			}
		}
	}
	if got := g.next("quiet-red-fox"); got != "quiet-red-fox-2" {
		t.Fatalf("resumed triple: %q", got)
	}
}

func TestIndependentGenerators(t *testing.T) {
	var first, second Generator
	first.next("calm-blue-otter")
	first.next("calm-blue-otter")
	if got := second.next("calm-blue-otter"); got != "calm-blue-otter-1" {
		t.Fatalf("new generator inherited counters: %q", got)
	}
	if got := first.next("calm-blue-otter"); got != "calm-blue-otter-3" {
		t.Fatalf("first generator lost its counter: %q", got)
	}
}

func TestConcurrentAllocation(t *testing.T) {
	for _, repeated := range []bool{false, true} {
		t.Run(fmt.Sprintf("repeated=%t", repeated), func(t *testing.T) {
			var g Generator
			const workers, perWorker = 16, 128
			ids := make(chan string, workers*perWorker)
			var wg sync.WaitGroup
			for range workers {
				wg.Go(func() {
					for range perWorker {
						if repeated {
							ids <- g.next("calm-blue-otter")
						} else {
							ids <- g.Next()
						}
					}
				})
			}
			wg.Wait()
			close(ids)
			seen := make(map[string]bool)
			counts := make(map[string]int)
			for id := range ids {
				if seen[id] {
					t.Fatalf("duplicate ID: %q", id)
				}
				seen[id] = true
				i := strings.LastIndexByte(id, '-')
				if i < 0 {
					t.Fatalf("missing suffix: %q", id)
				}
				if n, err := strconv.Atoi(id[i+1:]); err != nil || n < 1 {
					t.Fatalf("invalid suffix: %q", id)
				}
				counts[id[:i]]++
			}
			if len(seen) != workers*perWorker {
				t.Fatalf("got %d IDs, want %d", len(seen), workers*perWorker)
			}
			for base, count := range counts {
				for i := 1; i <= count; i++ {
					if !seen[fmt.Sprintf("%s-%d", base, i)] {
						t.Fatalf("missing suffix %d for %q", i, base)
					}
				}
			}
		})
	}
}

func TestCounterOverflow(t *testing.T) {
	const base = "calm-blue-otter"
	g := Generator{counts: map[string]uint64{base: math.MaxUint64 - 1}}
	if got := g.next(base); got != "calm-blue-otter-18446744073709551615" {
		t.Fatalf("last valid suffix: %q", got)
	}
	for range 2 {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("expected panic on counter overflow")
				}
			}()
			g.next(base)
		}()
	}
	if got := g.next("quiet-red-fox"); got != "quiet-red-fox-1" {
		t.Fatalf("unrelated triple after overflow: %q", got)
	}
}

func TestVocabulary(t *testing.T) {
	pattern := regexp.MustCompile(`^[a-z]+$`)
	for category, words := range map[string][]string{
		"adjectives": adjectives[:], "colors": colors[:], "animals": animals[:],
	} {
		if len(words) == 0 {
			t.Fatalf("empty category: %s", category)
		}
		seen := make(map[string]bool)
		for _, word := range words {
			if !pattern.MatchString(word) || seen[word] {
				t.Fatalf("invalid or duplicate %s word: %q", category, word)
			}
			seen[word] = true
		}
	}
}

func TestAllocatorBatchingAndCancellation(t *testing.T) {
	calls := 0
	a := NewAllocator(func(ctx context.Context, count int) ([]string, error) {
		if count != BatchSize {
			t.Errorf("reserve count=%d", count)
		}
		ids := make([]string, count)
		for i := range ids {
			ids[i] = fmt.Sprintf("calm-blue-otter-%d", calls*count+i+1)
		}
		calls++
		return ids, nil
	})
	for i := 1; i <= BatchSize+1; i++ {
		got, err := a.Next(t.Context(), "read_file")
		if err != nil || got != fmt.Sprintf("read_file-calm-blue-otter-%d", i) {
			t.Fatalf("allocation %d: %q %v", i, got, err)
		}
		if i == 1 {
			canceled, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := a.Next(canceled, "read"); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		}
	}
	if calls != 2 {
		t.Fatalf("reserve calls=%d", calls)
	}
}
func TestAllocatorCanceledWaiter(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	a := NewAllocator(func(ctx context.Context, n int) ([]string, error) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		var g Generator
		return g.Reserve(n)
	})
	done := make(chan error, 1)
	go func() { _, err := a.Next(context.Background(), "first"); done <- err }()
	t.Cleanup(func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	<-entered
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waiting := &observedContext{Context: ctx, entered: make(chan struct{})}
	second := make(chan error, 1)
	go func() { _, err := a.Next(waiting, "second"); second <- err }()
	select {
	case <-waiting.entered:
	case <-time.After(time.Second):
		t.Fatal("waiter did not enter cancellable admission")
	}
	cancel()
	select {
	case err := <-second:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled waiter remained blocked behind refill")
	}
}

type observedContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *observedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func TestAllocatorRejectsBadReservation(t *testing.T) {
	sentinel := errors.New("authority unavailable")
	for _, kind := range []string{"failure", "short", "duplicate", "invalid"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			a := NewAllocator(func(context.Context, int) ([]string, error) {
				calls++
				if kind == "failure" {
					return nil, sentinel
				}
				ids := make([]string, BatchSize)
				for i := range ids {
					ids[i] = fmt.Sprintf("calm-blue-otter-%d", i+1)
				}
				switch kind {
				case "short":
					ids = ids[:1]
				case "duplicate":
					ids[1] = ids[0]
				case "invalid":
					ids[0] = "opaque"
				}
				return ids, nil
			})
			for range 2 {
				if id, err := a.Next(t.Context(), "tool"); err == nil || id != "" {
					t.Fatalf("invalid authority accepted: %q %v", id, err)
				}
			}
			if calls != 2 {
				t.Fatal("failed reservation cached")
			}
		})
	}
}
func TestAllocatorConcurrent(t *testing.T) {
	var g Generator
	a := NewAllocator(func(_ context.Context, n int) ([]string, error) { return g.Reserve(n) })
	var wg sync.WaitGroup
	ids := make(chan string, 256)
	for range 8 {
		wg.Go(func() {
			for range 32 {
				id, err := a.Next(t.Context(), "tool")
				if err != nil {
					t.Error(err)
					return
				}
				ids <- id
			}
		})
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for id := range ids {
		if seen[id] {
			t.Fatal("duplicate", id)
		}
		seen[id] = true
	}
	if len(seen) != 256 {
		t.Fatal(len(seen))
	}
}
func TestPrefix(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"read_file", "read_file"}, {"../../EVIL<>name", "evil-name"}, {"", "id"}, {"日本語", "id"}, {strings.Repeat("a", 80), strings.Repeat("a", 64)},
	} {
		if got := Prefix(tc.input, "calm-blue-otter-1"); got != tc.want+"-calm-blue-otter-1" {
			t.Errorf("%q: %q", tc.input, got)
		}
	}
}
func TestRestoreAndReserveExhaustion(t *testing.T) {
	counts := map[string]uint64{"calm-blue-otter": 7}
	g, err := NewGenerator(counts)
	if err != nil {
		t.Fatal(err)
	}
	counts["calm-blue-otter"] = 100
	if got := g.next("calm-blue-otter"); got != "calm-blue-otter-8" {
		t.Fatal(got)
	}
	for _, a := range adjectives {
		for _, c := range colors {
			for _, n := range animals {
				counts[a+"-"+c+"-"+n] = math.MaxUint64
			}
		}
	}
	g, err = NewGenerator(counts)
	if err != nil {
		t.Fatal(err)
	}
	if ids, err := g.Reserve(1); err == nil || ids != nil {
		t.Fatalf("exhaustion: %v %v", ids, err)
	}
}
func BenchmarkAllocator(b *testing.B) {
	for _, kind := range []string{"local", "amortized-batches", "cold-batch"} {
		b.Run(kind, func(b *testing.B) {
			var g Generator
			a := NewAllocator(func(_ context.Context, n int) ([]string, error) { return g.Reserve(n) })
			if kind == "local" {
				a = Local()
			}
			ctx := context.Background()
			b.ReportAllocs()
			for b.Loop() {
				if kind == "cold-batch" {
					a = NewAllocator(func(_ context.Context, n int) ([]string, error) { return g.Reserve(n) })
				}
				if _, err := a.Next(ctx, "tool"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
