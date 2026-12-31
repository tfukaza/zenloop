// Command worker-client submits an assignment to a local ZenLoop Code worker.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/client"
)

func run() error {
	if len(os.Args) != 2 {
		return fmt.Errorf("usage: worker-client 'assignment'")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	worker, err := client.New(api.Ready{Version: api.Version, URL: os.Getenv("ZENLOOP_WORKER_URL")}, os.Getenv("ZENLOOP_WORKER_TOKEN"))
	if err != nil {
		return err
	}
	defer worker.Close()
	session, err := worker.Create(ctx)
	if err != nil {
		return err
	}
	start, err := worker.Start(ctx, session.ID, session.RootAgentID, api.MessageInput{Text: os.Args[1]})
	if err != nil {
		return err
	}
	for {
		snapshot, err := worker.Session(ctx, session.ID)
		if err != nil {
			return err
		}
		for _, agent := range snapshot.Agents {
			if agent.ID == start.AgentID && agent.Task != nil && agent.Task.Outcome != nil {
				if agent.Task.Outcome.Error != "" {
					return fmt.Errorf("agent %s: %s", agent.ID, agent.Task.Outcome.Error)
				}
				detail, err := worker.Agent(ctx, session.ID, session.RootAgentID)
				if err != nil {
					return err
				}
				for _, message := range detail.Messages {
					fmt.Println(string(message.Message))
				}
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
