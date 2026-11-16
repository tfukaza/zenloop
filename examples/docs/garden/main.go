// Command garden demonstrates Zenloop with a real OpenAI model.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/remote"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	clients, err := model.NewClientSet(map[string]model.Client{"openai": client})
	if err != nil {
		return err
	}
	m, err := clients.Select("openai", openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	socket := os.Getenv("GARDEN_SOCKET")
	if socket == "" {
		return fmt.Errorf("set GARDEN_SOCKET to a running Garden service socket")
	}
	broker, err := remote.New(ctx, remote.Config{SocketPath: socket, Namespace: "demo"})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := broker.Close(cleanup); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	root := &sdk.Agent{Clients: clients,
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model: m,
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{
		Messaging: broker,
		Delivery: sdk.DeliveryConfig{
			DisableIdleWakeup: true,
		},
	})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := session.Close(cleanup); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()

	sender, err := broker.Register(ctx, "docs-review-lead")
	if err != nil {
		return err
	}
	_, err = sender.Publish(ctx, session.Inbox(), messaging.Outgoing{Body: "The documentation deployment must include an internal-link check.", Urgency: messaging.Normal})
	if err != nil {
		return err
	}
	err = session.Start("Use the review-lead message in your inbox to propose a documentation deployment checklist.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)

	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
