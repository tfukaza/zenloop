# Queue resource attribution

This probe measures queue mechanics without SDK sessions, histories, transcripts,
models or inference. It compares the embedded broker, the remote client with a
separate Broker/Valkey service, and a basic Valkey Streams control.

Build and run from the repository root with the existing benchmark Python
environment (`psutil` is the only nonstandard Python dependency):

```sh
go build -o bin/queue-probe ./experiments/broker/queue
go -C code/broker build -o ../../bin/zlc-broker ./cli
experiments/bench/.venv/bin/python experiments/broker/queue_measure.py \
  --worker bin/queue-probe --service bin/zlc-broker \
  --valkey /absolute/path/to/valkey-server \
  --output bin/queue-attribution
```

On macOS, prefix the measurement command with `caffeinate -is` to prevent idle
sleep for that command's lifetime. Use a fresh output directory each time.
Source and binary snapshots should be retained for before/after comparisons.

The default matrix has 30 trials: three repetitions, 1 KiB/16 KiB bodies, direct
128-message queues for all modes, and 64 publications to 32 recipients for the
two broker modes. Each trial uses fresh processes and a fresh store. It records
12 seconds of empty idle time, publication, queued state, drain, drained state,
128 empty reads, and shutdown. Full message bytes, identities, FIFO order,
recipient counts, successful deletion, and empty final queues are checked.
`--modes`, `--scenarios`, `--sizes`, `--repeats`, and `--idle-seconds` select smaller
smoke runs. `--profile` writes client CPU/heap/allocation profiles; collect these
in separate diagnostic runs, not as timing or RAM comparisons.

Both Valkey modes use private Unix sockets and AOF with `appendfsync always` and
`no-appendfsync-on-rewrite no`; configuration is verified. Bare Valkey uses one
persistent Python connection for XADD, bounded XRANGE and XDEL. It does not
implement Broker's identities, quotas, callbacks, notification stream, durable
reservation journal or recovery. Bare wall times include Python workload code;
Python CPU/RAM are excluded from deployment measurements. The control establishes
primitive storage cost, not an interchangeable broker or pure transport overhead.
There is no bare fanout case because inline stream bodies would duplicate data
that the brokers share.

Raw per-trial JSON separates client, Broker and Valkey PIDs. RSS is sampled every
20 ms and at boundaries; short peaks can be missed. Client self/exit high-water
RSS complements the samples. The service's exit resource counter can include
descendants, so use sampled per-PID RSS for service/Valkey attribution. Linux uses
the existing GNU time launcher to avoid charging Python's inherited high-water
RSS to the Go client. Summing RSS double-counts shared pages.

Go snapshots distinguish live allocated heap, heap pages, stacks, cumulative
allocation bytes and goroutines. No collection is forced. Allocation deltas
include small probe/control/validation costs. Valkey INFO records allocator
memory, dataset memory, server CPU, command counts and AOF size at boundaries;
INFO itself contributes administrative commands and work. Internal Lua commands
are not network round trips. Cumulative high-water RSS is not current retained
RAM, and allocated heap is not a decomposition of RSS. These queue-only results
do not establish integrated Zenloop resource usage.

Check the measurement helpers without Valkey:

```sh
go test ./experiments/broker/queue
experiments/bench/.venv/bin/python -m unittest discover -s experiments/broker -p test_queue_measure.py
```

Messaging is inspired by [Kaleado/nqueue](https://github.com/Kaleado/nqueue) and
[Kaleado/nchat](https://github.com/Kaleado/nchat); implemented independently in Go.
