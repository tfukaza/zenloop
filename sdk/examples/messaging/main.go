// Command messaging drives an embedded message broker directly: a direct send,
// non-draining peeks, a failed and a successful consume, and a channel broadcast
// with ownership and deletion rules. No model, session, or network is started.
// Queue design credits are in sdk/messaging's package documentation.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
)

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) (err error) {
	broker, err := embedded.New(ctx, messaging.Config{Limits: messaging.Limits{
		MaxAgents: 8, MaxChannels: 32, MaxPendingMessages: 128, MaxPendingBytes: 1 << 20,
		MaxInboxMessages: 64, MaxInboxBytes: 256 << 10, MaxMessageBytes: 16 << 10,
	}})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err = errors.Join(err, broker.Close(cleanup))
	}()
	lead, err := broker.Register(ctx, "lead")
	if err != nil {
		return err
	}
	reviewer, err := broker.Register(ctx, "reviewer")
	if err != nil {
		return err
	}
	_, err = lead.Send(ctx, reviewer.ID(), messaging.Outgoing{Body: "Review the queue implementation."})
	if err != nil {
		return err
	}
	opts := messaging.ReadOptions{MaxMessages: 8, MaxBytes: 32 << 10, Wait: true}
	pending, err := reviewer.Peek(ctx, opts)
	if err != nil {
		return err
	}
	fmt.Println("Peek leaves pending:", len(pending))
	saveError := errors.New("simulated save failure")
	_, err = reviewer.Consume(ctx, opts, func(context.Context, []messaging.Message) error { return saveError })
	if !errors.Is(err, saveError) {
		return fmt.Errorf("expected save failure, got %v", err)
	}
	pending, err = reviewer.Peek(ctx, opts)
	if err != nil {
		return err
	}
	fmt.Println("After failed save:", len(pending))
	var saved []messaging.Message
	count, err := reviewer.Consume(ctx, opts, func(_ context.Context, batch []messaging.Message) error {
		saved = append(saved, batch...)
		return nil
	})
	if err != nil {
		return err
	}
	pending, err = reviewer.Peek(ctx, opts)
	if err != nil {
		return err
	}
	if count != 1 || len(saved) != 1 || len(pending) != 0 {
		return errors.New("unexpected consumption result")
	}
	fmt.Printf("Saved %d message from %s: %s\n", count, saved[0].From, saved[0].Body)
	fmt.Println("Remaining pending:", len(pending))
	worker, err := broker.Register(ctx, "worker")
	if err != nil {
		return err
	}
	team, err := reviewer.CreateChannel(ctx, "team", messaging.ChannelOptions{})
	if err != nil {
		return err
	}
	if _, err = worker.Subscribe(ctx, "team", messaging.ChannelOptions{}); err != nil {
		return err
	}
	receipt, err := lead.Publish(ctx, team, messaging.Outgoing{Body: "Review complete; prepare the next task."})
	if err != nil {
		return err
	}
	fmt.Println("Broadcast recipients:", receipt.Recipients)
	if _, err = reviewer.Consume(ctx, opts, func(_ context.Context, batch []messaging.Message) error {
		fmt.Println("Reviewer saved broadcast:", batch[0].Body)
		return nil
	}); err != nil {
		return err
	}
	pending, err = worker.Peek(ctx, opts)
	if err != nil {
		return err
	}
	fmt.Println("Worker still has its own copy:", len(pending))
	if err = reviewer.DeleteChannel(ctx, team, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrNotEmpty) {
		return fmt.Errorf("expected pending worker copy to prevent deletion, got %v", err)
	}
	if err = worker.Unsubscribe(ctx, team); err != nil {
		return err
	}
	if err = reviewer.DeleteChannel(ctx, team, messaging.DeleteChannelOptions{}); err != nil {
		return err
	}
	fmt.Println("Worker left; owner deleted the empty channel.")
	return nil
}
