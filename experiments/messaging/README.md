# Messaging backend evaluation

Experimental prototypes for [messaging Phase 1A](../../docs/archive/agent-messaging-plan/01-broker-inboxes.md).
This nested Go module adds no dependency, runtime worker, or connection to the
production SDK. Its interfaces are not a supported SDK API. Following
[the resource report](../../docs/archive/messaging-backend-evaluation.md), the hybrid plan
selected embedded local queues and a small client to shared Zenloop Garden/Valkey.
The production [Phase 1B API and example](../../docs/archive/agent-messaging-plan/01-broker-inboxes.md)
are separate from these preserved experiments.

Inspired by **Kaleado's [nqueue](https://github.com/Kaleado/nqueue) and
[nchat](https://github.com/Kaleado/nchat)**; independently implemented in Go.

## Runnable demo

From the repository root:

```sh
go -C experiments/messaging run ./examples/demo
go -C experiments/messaging run ./examples/demo -backend embedded
go -C experiments/messaging run ./examples/demo -backend valkey -address 127.0.0.1:6379
```

The first command leaves messaging disabled. Neither import nor default execution
constructs a client or starts a server. Importing the client does have binary and
initialization cost; the benchmark measures that separately.

The enabled demo publishes a review request, inspects it without draining, fails
one save and verifies retention, saves successfully, then cancels and joins an
empty consumer. Both implementations use this callback contract:

```go
err := q.Publish(ctx, "reviewer", messaging.Message{
    ID: "review-1", From: "lead", Body: "Review the queue implementation.",
})
if err != nil {
    return err
}
return q.Consume(ctx, "reviewer", 8,
    func(ctx context.Context, batch []messaging.Message) error {
        return saveMessages(ctx, batch)
    },
)
```

`Consume` blocks for one batch. Nil consumes it; an error retains it. A host can
call it repeatedly, but must stop or handle an error rather than spin on a failed
save. There are no polling timers, automatic processing retries, or worker per
publication. The host owns and joins its consumer goroutines.

## Reproduce the measurements

Use Go 1.26+ and Python with `psutil` (`bench/.venv/bin/python` already supplies it
when the existing benchmark environment is installed). Supply an actual Valkey
server executable; the runner starts and stops its own isolated server for each
trial on an ephemeral loopback port. It never uses or clears an existing server.

For the pinned native build used in the report:

```sh
mkdir -p bin/messaging-evaluation
curl --fail --location https://github.com/valkey-io/valkey/archive/refs/tags/9.1.3.tar.gz \
  --output bin/messaging-evaluation/valkey-9.1.3.tar.gz
tar -xzf bin/messaging-evaluation/valkey-9.1.3.tar.gz -C bin/messaging-evaluation
make -C bin/messaging-evaluation/valkey-9.1.3 -j4 BUILD_TLS=no
bench/.venv/bin/python experiments/messaging/run.py \
  --server bin/messaging-evaluation/valkey-9.1.3/src/valkey-server \
  --output bin/messaging-evaluation/my-run --repeats 3 --idle-seconds 5
```

The output directory must be new. Add `--smoke --idle-seconds 0.2` for a quick
one-agent check; smoke numbers are not acceptance measurements. No LLM API or
credentials are used. The local non-TLS server build is for these loopback tests,
not a deployment prescription for communication between containers.

The runner builds four executables:

- `control`: identical idle SDK sessions without importing messaging or Valkey.
- `worker`: adapter-linked disabled, default-buffer Valkey, and tuned Valkey modes.
- `worker-local`: embedded queues with the Valkey source excluded by the
  experiment-only `embeddedonly` build tag.
- `demo`: the runnable behavior example.

The ordinary SDK still needs no build tag to omit messaging. `embeddedonly` is
just an experimental binary-comparison mechanism, not the production API design.

Each enabled worker represents its logical agents using separate real SDK root
sessions; actual subagent execution and messaging integration are deferred. The
model fails if called. One process shares one Valkey client, with a blocked read
per inbox; the connection cost of that topology is deliberately visible.

Both profiles force a standalone client, enable pipelining for cancellable
blocking reads, and disable command retries. The default profile retains client
buffer/cache/multiplex settings. The tuned profile disables caching, uses one
pipeline connection, ring scale 8, 16 KiB read/write buffers, and a bounded
blocking pool. No process-wide GC or scheduler tuning is applied.

## Test and resource contracts

```sh
go -C experiments/messaging test ./...
ZENLOOP_TEST_VALKEY=127.0.0.1:6379 go -C experiments/messaging test -race ./...
go -C experiments/messaging vet ./...
```

Real-server checks are opt-in; the ordinary suite covers the embedded backend.
The same tests cover ordering, snapshots, saved/failed/canceled batches, capacity,
blocked-read cancellation, shutdown, concurrent publishers, namespace isolation,
and reconnecting to pending messages. The real-server suite also checks both
client profiles. Test readiness may sample server state; production consumers do
not. The measurement parent samples OS resources every 20 ms.

Limits apply to body bytes and pending entries, including active handlers.
Accepted embedded bodies are copied once so a small string cannot retain a large
caller backing allocation. A failed handler may mutate its batch without changing
the queue. One owner per inbox is an explicit prototype assumption; independent
processes are assigned different receivers in the cross-process ring.

Valkey publication and successful consumption/accounting use small server-side
scripts so capacity and deletion remain atomic within this single-node test.
After a handler succeeds, acknowledgment has a bounded three-second finalization
context even if its caller was just canceled. Network failure can still leave an
uncertain outcome; neither prototype promises an atomic transaction with external
history storage. Valkey Close cancels owned reads before closing the client.

No channels, distributed identity locks, durable SDK restoration, A2A gateway,
agent-definition loading, or agent tools are implemented here. Persistence is
disabled for measurement. Close does not delete another client's shared keys;
the runner instead terminates each dedicated trial server.
