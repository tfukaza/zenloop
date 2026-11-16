---
layout: ../../../layouts/Docs.astro
title: "Garden API and CLI reference"
---

# Garden API and CLI reference


## Example

Connects a real-model session to an existing Garden broker, publishes a review instruction to its inbox, then asks the model to use that message. The service must use namespace demo. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

```go
func example(ctx context.Context) error {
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
	defer broker.Close(context.Background())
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
	defer session.Close(context.Background())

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
```

<details>
<summary>Complete runnable program and setup</summary>

Run from the repository root. These examples use `gpt-6.1-sol` and make real provider requests; model output can vary. The complete program adds imports, Ctrl-C handling, bounded cleanup, and command-line error reporting.

```sh
export GARDEN_SOCKET="/absolute/path/to/garden.sock"
go run ./examples/docs/garden
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/garden/main.go)

```go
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

```

</details>

The service API consists of Config, Start, and Server lifecycle operations. Remote broker operations implement the SDK messaging contract. CLI flags configure service transport, storage, Valkey, and limits. The reference below is derived from exported source and the executable's own flag definitions.

## API reference

[Exported types, fields, functions, and methods](/docs/reference/garden/).

- [`sdk/messaging`](/docs/reference/sdk/messaging/)
- [`sdk/messaging/embedded`](/docs/reference/sdk/messaging/embedded/)
- [`sdk/messaging/remote`](/docs/reference/sdk/messaging/remote/)
- [`sdk/messaging/tools`](/docs/reference/sdk/messaging/tools/)
- [`garden`](/docs/reference/garden/)

## Executable flags

```text
Usage of /Users/tomokif/Library/Caches/go-build/c1/c1d4276333a967b6d3d5c115d0941d594830bfdf042cf82bd8a95205cb73019d-d/cli:
  -data string
    	absolute persistent directory
  -listen string
    	TLS listen address instead of -socket
  -namespace string
    	shared namespace (default "demo")
  -socket string
    	absolute service socket path
  -tls-cert string
    	server PEM certificate file
  -tls-client-ca string
    	trusted client CA PEM file
  -tls-client-identities string
    	comma-separated allowed client URI SAN identities
  -tls-key string
    	server PEM private key file
  -valkey string
    	absolute Valkey executable path
```

## Continue reading

- [Garden architecture](/docs/garden/architecture/)
- [Run two agents with Garden](/docs/garden/tutorial/)
- [Service configuration and lifecycle](/docs/garden/lifecycle/)
- [Remote clients and transports](/docs/garden/clients/)
- [Queues, channels, and delivery semantics](/docs/garden/delivery/)
- [Operations and troubleshooting](/docs/garden/operations/)

