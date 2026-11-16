//go:build !embeddedonly

// Messaging experiment inspired by Kaleado's nqueue and nchat:
// https://github.com/Kaleado/nqueue and https://github.com/Kaleado/nchat.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	messaging "github.com/tfukaza/zenloop/experiments/messaging"
)

func main() {
	backend := flag.String("backend", "disabled", "disabled, embedded, or valkey")
	address := flag.String("address", "127.0.0.1:6379", "explicit Valkey address")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, *backend, *address); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, backend, address string) error {
	if backend == "disabled" {
		fmt.Println("Messaging disabled: no queue, client, or connection created.")
		return nil
	}
	l := messaging.Limits{Messages: 128, Bytes: 1 << 20, InboxMessages: 64, InboxBytes: 1 << 19, MessageBytes: 16 << 10}
	var q messaging.Queue
	var err error
	switch backend {
	case "embedded":
		q, err = messaging.NewMemory([]string{"reviewer"}, l)
	case "valkey":
		q, err = messaging.NewValkey(ctx, messaging.ValkeyConfig{Address: address, Namespace: fmt.Sprintf("demo-%d", os.Getpid()), Inboxes: []string{"reviewer"}, Limits: l, Tuned: true})
	default:
		return fmt.Errorf("unknown backend %q", backend)
	}
	if err != nil {
		return err
	}
	defer q.Close()
	if err = q.Publish(ctx, "reviewer", messaging.Message{ID: "review-1", From: "lead", Body: "Review the queue implementation."}); err != nil {
		return err
	}
	pending, err := q.Peek(ctx, "reviewer", 8)
	if err != nil {
		return err
	}
	fmt.Println("Peek leaves pending:", len(pending))
	saveError := errors.New("simulated save failure")
	if err = q.Consume(ctx, "reviewer", 8, func(context.Context, []messaging.Message) error { return saveError }); !errors.Is(err, saveError) {
		return fmt.Errorf("expected save failure, got %v", err)
	}
	pending, err = q.Peek(ctx, "reviewer", 8)
	if err != nil {
		return err
	}
	if len(pending) != 1 {
		return errors.New("failed save lost message")
	}
	fmt.Println("After failed save:", len(pending))
	var saved []messaging.Message
	if err = q.Consume(ctx, "reviewer", 8, func(_ context.Context, b []messaging.Message) error { saved = append(saved, b...); return nil }); err != nil {
		return err
	}
	pending, err = q.Peek(ctx, "reviewer", 8)
	if err != nil {
		return err
	}
	if len(saved) != 1 || len(pending) != 0 {
		return errors.New("unexpected consumption")
	}
	fmt.Println("Saved:", saved[0].Body, "Pending:", len(pending))
	waitCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- q.Consume(waitCtx, "reviewer", 8, func(context.Context, []messaging.Message) error { return errors.New("unexpected message") })
	}()
	cancel()
	if err = <-done; !errors.Is(err, context.Canceled) {
		return fmt.Errorf("idle cancellation: %w", err)
	}
	fmt.Println("Idle consumer canceled and joined.")
	return nil
}
