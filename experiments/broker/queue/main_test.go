package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

func TestBodyValidation(t *testing.T) {
	want := "00000027:" + strings.Repeat("b", 1024-9)
	if got := body(27, 1024); got != want {
		t.Fatal("body differs from independent fixture")
	}
	if err := validateBody(want, 27, 1024); err != nil {
		t.Fatal(err)
	}
	for _, at := range []int{0, 8, 9, 512, 1023} {
		bad := []byte(want)
		bad[at] = '!'
		if err := validateBody(string(bad), 27, 1024); err == nil {
			t.Fatalf("accepted corruption at %d", at)
		}
	}
	for _, bad := range []string{"", want[:1023], want + "x", "00000028:" + want[9:]} {
		if err := validateBody(bad, 27, 1024); err == nil {
			t.Fatal("accepted malformed body")
		}
	}
}

func TestEmbeddedWorkload(t *testing.T) {
	for _, scenario := range []string{"direct", "fanout"} {
		t.Run(scenario, func(t *testing.T) {
			w, err := setup(t.Context(), "embedded", "", scenario, 1024, 3)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := w.broker.Close(ctx); err != nil {
					t.Error(err)
				}
			})
			if _, err := w.drain(t.Context()); err == nil {
				t.Fatal("accepted drain before fill")
			}
			if _, err := w.empty(t.Context()); err == nil {
				t.Fatal("accepted empty probe before drain")
			}
			if n, err := w.fill(t.Context()); err != nil || n != 3 {
				t.Fatalf("fill %d: %v", n, err)
			}
			if _, err := w.fill(t.Context()); err == nil {
				t.Fatal("accepted duplicate fill")
			}
			messages, err := w.readers[0].Peek(t.Context(), readOptions)
			if err != nil || len(messages) != 3 {
				t.Fatalf("peek %v: %v", messages, err)
			}
			for _, change := range []func(*messaging.Message){
				func(m *messaging.Message) { m.ID = messages[1].ID },
				func(m *messaging.Message) { m.From = "someone-else" },
				func(m *messaging.Message) { m.Queue = "another-queue" },
				func(m *messaging.Message) { m.Urgency = messaging.Urgent },
				func(m *messaging.Message) { m.Body = m.Body[:len(m.Body)-1] + "!" },
			} {
				bad := messages[0]
				change(&bad)
				if err := w.verify(bad, 0); err == nil {
					t.Fatal("accepted altered message")
				}
			}
			if n, err := w.drain(t.Context()); err != nil || n != 3*len(w.readers) {
				t.Fatalf("drain %d: %v", n, err)
			}
			if _, err := w.drain(t.Context()); err == nil {
				t.Fatal("accepted duplicate drain")
			}
			if n, err := w.empty(t.Context()); err != nil || n != 128 {
				t.Fatalf("empty %d: %v", n, err)
			}
		})
	}
}

func TestInvalidSetup(t *testing.T) {
	for _, c := range []struct {
		mode, scenario string
		size, count    int
	}{
		{"unknown", "direct", 1024, 1}, {"embedded", "unknown", 1024, 1},
		{"embedded", "direct", 7, 1}, {"embedded", "direct", 1024, 0},
		{"embedded", "direct", 1024, 129},
	} {
		if _, err := setup(t.Context(), c.mode, "", c.scenario, c.size, c.count); err == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
}
