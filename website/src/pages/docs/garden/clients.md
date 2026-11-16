---
layout: ../../../layouts/Docs.astro
title: "Remote clients and transports"
---

# Remote clients and transports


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

Construct one remote broker per process and share it across that process's sessions. Unix sockets support private same-user operation; authenticated TLS requires immutable certificates, client authorities, and exact allowed URI SAN identities. Closing a client releases its registrations without stopping the shared service. Do not assume a stale handle regains ownership after a reconnect or reused name.

## Detailed contract and examples

## Zenloop Garden

An optional local messaging service with durable direct inboxes and named broadcast
channels. The separate module owns the Valkey dependency; the SDK client uses only
the standard library. Embedded remains the smaller local-only choice. Messaging
is off by default and configuration uses Go values.

Inspired by [Kaleado/nqueue](https://github.com/Kaleado/nqueue) and
[Kaleado/nchat](https://github.com/Kaleado/nchat); independently implemented in Go.
See the [Phase 3B contract](https://github.com/tfukaza/zenloop/blob/main/docs/archive/agent-messaging-plan/03b-channels.md).

Build the service from the repository root with `go -C garden build -o ../bin/garden ./cli`.
The executable is `bin/garden`.

## Run the two-process demo

Use Go 1.26+ on macOS/Linux and an explicitly supplied Valkey executable (tested with
9.1.3). The greenfield prototype uses wire and store version 1. From the repository root:

```sh
garden_dir=$(mktemp -d /tmp/garden-demo.XXXXXX)
go -C garden run ./cli \
  -socket "$garden_dir/garden.sock" -data "$garden_dir/data" \
  -valkey /absolute/path/to/valkey-server
```

In a second terminal, use the actual socket path:

```sh
go -C garden run ./examples/demo -socket /tmp/garden-demo.XXXXXX/garden.sock
```

The reviewer registers two subscribers and prints their team channel. In another
terminal, publish to that channel:

```sh
go -C garden run ./examples/demo -socket /tmp/garden-demo.XXXXXX/garden.sock \
  -role lead -queue THE_PRINTED_CHANNEL_ID
```

The demo shows failed-save retention, independent broadcast copies, unread deletion
rejection, unsubscribe, owner deletion and trusted host cleanup of an orphan.
Add `-pause 10s` to the reviewer and restart Zenloop Garden during the save to exercise
recovery. Restart with the same data directory/configuration within the recovery
and lease budgets. For an abrupt-crash demonstration, build/run the service binary
directly rather than killing the `go run` parent. Ctrl-C stops the service and its
owned Valkey while preserving durable data.

## SDK and service configuration

Construct `remote.New(ctx, remote.Config{SocketPath: path, Namespace: "demo"})` and
pass the broker to `sdk.SessionConfig.Messaging`, or call broker/agent methods
directly. Share one client per process. Closing it releases only its registrations;
it never stops the shared service. Unregister targets that client's registrations.
Agent handles bind sender identity to their original registration.

Garden coordinates [readable identities](/docs/sdk/resources/) across its connected
processes. Clients reserve
up to 32 three-word IDs at a time; the service persists per-word-triple counters
before acknowledging reservations. Unused IDs are never recycled. Inbox, channel,
and message IDs use the same authority, with their kind as a prefix. Counters survive
service restarts and outlive agent deletion. Separate Garden stores are separate ID
namespaces. The word vocabulary is fixed within a store version; changing it requires
a new store version. Each SDK session caches its reservations in batches of 32.

Start the service with `garden.Start(ctx, Config{...})`. Required: absolute socket,
data-directory and Valkey executable paths, namespace, positive MaxClients and
MaxPendingChannelOperations, and Messaging with positive limits. Shared policy/hooks
run in this service; consumption handlers stay in their client processes. Broker
channel administration trusts connected same-user hosts; agent methods apply policy.

Defaults remain heartbeat 5s, lease 60s, client recovery 30s, channel urgency Normal and
echo disabled. Server batches default to 64 messages and max(256 KiB,MaxMessageBytes).
Caller read budgets may be smaller. Batches are capped at 16,384 messages/16 MiB;
messages must fit the service byte budget. Channel listings must fit the bounded
frame size. All limits/configuration are snapshotted Go values, with no live setters
or configuration files. Demo limits are Go constants, including 64 pending channel
operations.

Each publication stores one body, referenced by deliveries and unresolved read
results. Shared-body admission/accounting/journal updates commit atomically with
AOF fsync before success. Public unsubscribe/delete waits release the client's
control slot while saves complete, use push notifications, and persist across
service restarts. Canceled lifecycle calls can return before bounded background
cleanup reopens their fence. No per-channel workers, message polling or weaker
durability mode.

Directories must be private and owned by the current user; sockets use mode `0600`.
Zenloop Garden starts/adopts its verified socket-only Valkey and locks the data directory.
This same-user prototype does not provide secured cross-container networking or A2A.
External history storage is not part of a queue transaction, and restoring a crashed
Zenloop process remains unsupported. Lease expiry fences/discards that client's own
inboxes and memberships while preserving channels and other clients' deliveries.

## Check and measure

Ordinary checks require neither Valkey nor provider keys:

```sh
go -C garden test -race ./...
go -C garden vet ./...
go -C garden build ./cli ./examples/... ./evaluation/...
```

Isolated real-server tests include dropped replies and actual process termination:

```sh
ZENLOOP_TEST_VALKEY_BINARY=/absolute/path/to/valkey-server \
  python3 garden/scripts/test-integration.py
```

See the [Phase 3B resource report](https://github.com/tfukaza/zenloop/blob/main/docs/archive/zengarden-channels-evaluation.md).

The resource runner needs Python/psutil (available in the existing bench virtualenv):

```sh
bench/.venv/bin/python garden/evaluation/measure.py \
  --valkey /absolute/path/to/valkey-server \
  --output bin/garden-evaluation/my-phase3b-run --repeats 3 --idle-seconds 2
python3 garden/evaluation/summarize.py bin/garden-evaluation/my-phase3b-run \
  --output /tmp/garden-summary.json
```

Output must be a new directory. `--smoke --repeats 1 --idle-seconds .2` validates the
runner only. Full runs include the original direct comparisons, channel fanout,
AOF rewrites during a pending backlog/read-result pins, thirty-second sparse traffic,
and twelve-second heartbeat windows. Startup and active RSS are sampled separately
at 20 ms; short peaks may be missed. Shared service/Valkey and available OS counters
are reported separately. A missed rewrite child is not zero memory, and summed RSS
can double-count physical pages. File growth is not disk-write count.

All probe modes link the remote client and create idle SDK sessions beside raw
inboxes; no inference runs. Burst latency includes backlog/rewrite/drain time.
Sparse latency includes driver dispatch and sequential per-process inbox draining.
These are not full SDK/provider/tool resource or latency guarantees.

## Queue CPU and memory attribution

The [queue review](https://github.com/tfukaza/zenloop/blob/main/docs/queue-performance-review.md) compares embedded queues,
the remote client and shared service, and bare Valkey with the same AOF durability.
See the [queue-only probe](https://github.com/tfukaza/zenloop/blob/main/garden/evaluation/queue/README.md) for reproducible commands.

## Integrated SDK resource measurements

The [Phase 4 resource report](https://github.com/tfukaza/zenloop/blob/main/docs/archive/zengarden-integrated-evaluation.md) records
792 valid trials and the remaining RAM-budget failures. Phase 4 uses real SDK sessions and all four adapters against a separate scripted
HTTP fixture. It performs no inference, reads no API keys, and retains complete
histories. See the [historical workload specification](https://github.com/tfukaza/zenloop/blob/main/docs/archive/agent-messaging-plan/04-integrated-resource-gate.md).

Run this small integrated demo first (eight sessions, four active, two exchanges,
both urgent/normal message sizes):

```sh
bench/.venv/bin/python garden/evaluation/integrated_measure.py \
  --valkey /absolute/path/to/valkey-server \
  --output bin/garden-evaluation/my-phase4-demo \
  --providers openai --modes embedded --scenarios burst --rounds 2 --repeats 1
```

The full native matrix uses the default fifty exchanges, twelve-second idle windows,
three repetitions and all scenarios/providers/backends:

```sh
bench/.venv/bin/python garden/evaluation/integrated_measure.py \
  --valkey /absolute/path/to/valkey-server \
  --output bin/garden-evaluation/my-phase4-native
python3 garden/evaluation/integrated_summarize.py \
  bin/garden-evaluation/my-phase4-native --output /tmp/phase4-summary.json
```

There are 396 trials per platform. Idle and sparse windows alone require about
forty minutes. Each trial writes its own `trial-*/result.json` and stderr logs;
the runner writes a final summary. Failed trials retain evidence and invalidate
the measurements. New output directories are required. The command's exit status
checks execution and data integrity. Summaries report memory usage without a
RAM threshold or pass/fail gate. Short, filtered, and profiled runs describe only
their selected workloads; keep runtime settings comparable when comparing builds.

On macOS, prefix long measurement commands with `caffeinate -is` to prevent idle
sleep only for that command's lifetime. It does not keep the display awake.
Host suspension or a wall/monotonic clock discontinuity invalidates a trial;
the runner preserves its failure instead of treating lease expiry as success.

To reproduce Linux containers on an arm64 host, build the measurement-only image
and cross-compile the two Go commands. Use the host's architecture for GOARCH:

```sh
docker build -t zenloop-measure:phase4 -f garden/evaluation/Dockerfile garden
mkdir -p bin/garden-evaluation/linux-binaries
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go -C garden build \
  -o ../bin/garden-evaluation/linux-binaries/integrated-probe ./evaluation/integrated
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go -C garden build \
  -o ../bin/garden-evaluation/linux-binaries/garden ./cli
docker run --rm --init --network none \
  --mount type=bind,src="$PWD",dst=/repo,readonly \
  --mount type=bind,src="$PWD/bin/garden-evaluation",dst=/results \
  -e ZENLOOP_GO_VERSION="$(go version)" \
  zenloop-measure:phase4 python garden/evaluation/integrated_measure.py \
  --valkey /usr/local/bin/valkey-server --output /results/my-phase4-linux \
  --worker /repo/bin/garden-evaluation/linux-binaries/integrated-probe \
  --service /repo/bin/garden-evaluation/linux-binaries/garden
```

The image pins Python and Valkey sources and adds psutil and GNU time solely for measurements;
it is not an SDK or deployment dependency. Fixture HTTP stays on loopback, Valkey
uses its private Unix socket, and the container needs no network during trials.
Temporary transcripts and Valkey data live in the container's `/tmp`.

Linux launches each worker through GNU time and samples the actual Go child PID.
This isolates the child's full-lifetime RSS from Python's inherited pre-exec RSS.
The small launcher is reported separately from SDK/runtime memory; its raw inherited
high-water counter is not charged to Zenloop. Worker self-HWM, sampled Go RSS and
GNU time's post-exit child HWM all contribute to the SDK measurements. PID discovery follows
readiness, so early startup is covered by the worker's ready/exit high-water counters.

To investigate a selected failing workload, add `--profile` and filter with
`--providers`, `--modes` and `--scenarios`. CPU, allocation, heap and blocking
profiles appear under each trial's `profiles-*` directory. Keep diagnostics separate
from timing/RAM acceptance runs; no GC tuning or forced collection is used.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/messaging/remote/).


## Continue reading

- [Garden architecture](/docs/garden/architecture/)
- [Run two agents with Garden](/docs/garden/tutorial/)
- [Service configuration and lifecycle](/docs/garden/lifecycle/)
- [Queues, channels, and delivery semantics](/docs/garden/delivery/)
- [Operations and troubleshooting](/docs/garden/operations/)
- [Garden API and CLI reference](/docs/garden/api/)

