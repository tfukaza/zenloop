// SDK-only baseline; deliberately does not import the messaging prototypes/client.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/tfukaza/zenloop/experiments/messaging/internal/host"
)

func main() {
	agents := flag.Int("agents", 1, "idle SDK sessions")
	flag.Parse()
	if err := run(*agents); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(agents int) error {
	ctx := context.Background()
	sessions, err := host.New(ctx, agents)
	if err != nil {
		return err
	}
	defer host.Close(ctx, sessions)
	out := json.NewEncoder(os.Stdout)
	if err = out.Encode(map[string]any{"event": "ready", "stats": host.Stats()}); err != nil {
		return err
	}
	in := json.NewDecoder(os.Stdin)
	for {
		var command struct{ Op string }
		if err = in.Decode(&command); err != nil {
			return err
		}
		if command.Op == "stop" {
			return nil
		}
		if command.Op != "stats" {
			return fmt.Errorf("unsupported control command %q", command.Op)
		}
		if err = out.Encode(map[string]any{"event": "stats", "stats": host.Stats()}); err != nil {
			return err
		}
	}
}
