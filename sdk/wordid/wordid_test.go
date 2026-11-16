package wordid

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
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
