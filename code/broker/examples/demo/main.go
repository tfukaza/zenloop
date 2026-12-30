// Command demo broadcasts between two local processes through ZenLoop Code Message Broker.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tfukaza/zenloop/code/brokerclient"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	socket := flag.String("socket", "", "service socket")
	role := flag.String("role", "reviewer", "reviewer or lead")
	queue := flag.String("queue", "", "team channel ID (lead only)")
	pause := flag.Duration("pause", 0, "reviewer save delay to demonstrate service restart")
	flag.Parse()
	if *role != "reviewer" && *role != "lead" {
		return errors.New("role must be reviewer or lead")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c, err := brokerclient.New(ctx, brokerclient.Config{SocketPath: *socket, Namespace: "demo"})
	if err != nil {
		return err
	}
	defer c.Close(context.Background())
	owner, err := c.Register(ctx, *role)
	if err != nil {
		return err
	}
	if *role == "lead" {
		if *queue == "" {
			return errors.New("lead requires -queue")
		}
		r, err := owner.Publish(ctx, messaging.QueueID(*queue), messaging.Outgoing{Body: "Review the implementation."})
		if err == nil {
			fmt.Printf("Published %s to %s; recipients: %d\n", r.MessageID, r.Queue, r.Recipients)
		}
		return err
	}
	team, err := owner.CreateChannel(ctx, "team", messaging.ChannelOptions{})
	if err != nil {
		return err
	}
	worker, err := c.Register(ctx, "worker")
	if err != nil {
		return err
	}
	if _, err = worker.Subscribe(ctx, "team", messaging.ChannelOptions{}); err != nil {
		return err
	}
	fmt.Println("Team channel:", team)
	opts := messaging.ReadOptions{MaxMessages: 8, MaxBytes: 64 << 10, Wait: true}
	failed := errors.New("demonstration save failure")
	_, err = owner.Consume(ctx, opts, func(context.Context, []messaging.Message) error { return failed })
	if !errors.Is(err, failed) {
		return fmt.Errorf("expected failed save: %w", err)
	}
	fmt.Println("Failed save retained the broadcast.")
	_, err = owner.Consume(ctx, opts, func(ctx context.Context, ms []messaging.Message) error {
		fmt.Println("Saving batch; restart ZenLoop Code Message Broker now if using -pause.")
		if *pause > 0 {
			t := time.NewTimer(*pause)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
			}
		}
		for _, m := range ms {
			fmt.Printf("Saved %s from %s: %s\n", m.ID, m.From, m.Body)
		}
		return nil
	})
	if err != nil {
		return err
	}
	pending, err := worker.Peek(ctx, opts)
	if err != nil {
		return err
	}
	fmt.Printf("Worker still has its independent copy: %d\n", len(pending))
	if err = owner.DeleteChannel(ctx, team, messaging.DeleteChannelOptions{}); !errors.Is(err, messaging.ErrNotEmpty) {
		return fmt.Errorf("expected unread deletion rejection: %v", err)
	}
	if err = worker.Unsubscribe(ctx, team); err != nil {
		return err
	}
	if err = owner.DeleteChannel(ctx, team, messaging.DeleteChannelOptions{}); err != nil {
		return err
	}
	fmt.Println("Worker left; owner deleted the empty channel.")
	orphan, err := owner.CreateChannel(ctx, "orphan", messaging.ChannelOptions{})
	if err != nil {
		return err
	}
	if err = c.Unregister(ctx, owner.ID()); err != nil {
		return err
	}
	if err = c.DeleteChannel(ctx, orphan, messaging.DeleteChannelOptions{}); err != nil {
		return err
	}
	fmt.Println("Owner left; trusted host deleted the orphaned channel.")
	return nil
}
