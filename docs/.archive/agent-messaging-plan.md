# Agent messaging design draft

Status: Phase 1A experiments, Phase 1B's common API/embedded inboxes, and Phase 2's
named broadcast channels are implemented. Phase 3A adds the optional local
ZenLoop Garden direct-inbox prototype. Phase 3B implements durable channels on the remote backend.
The SDK already binds brokers to sessions and schedules delivery at task/turn boundaries.
Phase 4 measures that integration with real adapters and scripted local responses.
Its [completed evaluation](zengarden-integrated-evaluation.md) retains the observed
resource measurements under the former RAM target, which has been retired.
Phase 5 adds per-agent delivery hooks, construction-time limits, idle wake policy,
and explicitly selected messaging tools. Review subsequent phases individually
before implementation.
Its [focused resource comparison](../benchmarks/messaging/messaging-phase5-resources.md) preserves memory
increases and latency outliers across its selected workloads.

The final [queue CPU and memory review](../benchmarks/messaging/queue-performance-review.md) adds measured
local optimizations and a bare-Valkey attribution control. The greenfield prototype
uses wire/store version 1; declarative teams remain deferred.

## Purpose and scope

Build optional messaging for agents and sessions, with eventual communication
between ZenLoop processes/containers and an A2A adapter. Messaging is off by
default. The selected architecture is embedded queues within a process and a
small standard-library client to a shared ZenLoop Garden service for IPC. ZenLoop Garden
owns the Valkey client and a private Valkey service. There is no Valkey dependency
in the SDK. Select a backend at construction; no automatic discovery or migration.

ZenLoop has no process RAM cap or fixed RSS acceptance target. Resource
measurements record each process's peak, not only averages or summed RSS.
Shared broker/gateway resources also count toward aggregate deployment cost.
Memory efficiency remains a measured engineering goal.

This design is inspired by **Kaleado's [nqueue](https://github.com/Kaleado/nqueue)
and [nchat](https://github.com/Kaleado/nchat)**. Their separation of queue delivery,
agent lifecycle, urgency, and chat history informs this proposal. Implement the
Go code independently and include this attribution and both links in the eventual
Go package documentation as well as this specification.

Do not add competing consumers, processing acknowledgments, processing retries,
retained broker chat history, or a CLI chat interface. Existing roots can use a host-shared
broker; asynchronous child execution is also implemented separately. A team uses one selected broker
and namespace; local and remote backends are not transparently federated.

## Review sequence

| Phase | Design to review | Completion boundary |
| --- | --- | --- |
| [1A/1B. Evaluation, common API, embedded inboxes](agent-messaging-plan/01-broker-inboxes.md) | Implemented: standalone local broker and reviewed experiments | No channels or agent-run integration |
| [2. Channels and ownership](agent-messaging-plan/02-channels-ownership.md) | Implemented: broadcast, membership, deletion, access policy | Broker API only; no new session integration |
| [3A. ZenLoop Garden direct inboxes](agent-messaging-plan/03a-zengarden.md) | Implemented: durable local IPC and recovery | Historical direct-inbox prototype; fresh store format in Phase 3B |
| [3B. Remote channels](agent-messaging-plan/03b-channels.md) | Implemented: channel parity and shared durable payloads | Version 1 store |
| [4. Integrated resource gate](agent-messaging-plan/04-integrated-resource-gate.md) | Implemented and evaluated: 792 accepted trials, measured formatter optimization | Historical resource measurements; fixed RAM gate retired |
| 5. Delivery customization and tools | Implemented: [delivery hooks](agent-messaging-plan/03-explicit-delivery.md), [wakeup controls](agent-messaging-plan/04-automatic-scheduling.md), and [selected tools](agent-messaging-plan/05-tools-examples.md) | Typed session limits, per-agent callbacks, explicit insertion without inference, shared scheduler |
| [Final queue review](../benchmarks/messaging/queue-performance-review.md) | Completed: embedded/remote review, CPU/allocation reductions, and durable bare-Valkey control | Remote end-to-end CPU remains inconclusive; no new RAM compliance claim |
| [6. Declarative teams](#phase-6-declarative-teams) | Deferred for joint design with agent snapshots | Reuse the implemented subagent runtime |

Each phase depends on the preceding phases. Review its design before requesting
implementation; do not automatically implement or advance to the next phase.
Intermediate phases deliberately expose less functionality than the final design.
Introduce each hook with the behavior it controls, rather than adding empty
scaffolding for later phases.

## Shared configuration and hook contracts

- Use typed Go configuration. Broker/session limits are fixed at construction;
  per-agent callbacks follow the existing Session.Update mechanism. Runtime callbacks
  may consult application-owned state; do not add configuration files or loaders.
- Keep callbacks optional and typed. Export default policy and formatter functions
  for composition; do not introduce a middleware or plugin framework.
- Run callbacks outside broker state locks with cancellation and owned snapshots.
  They may run concurrently; applications synchronize shared state. Callbacks must
  not synchronously mutate or wait on the same broker.
- Harness-controlled sender/message identity, safe tool-result ordering, and
  consume-after-history-commit remain invariants. Revalidate relevant state after
  callbacks before committing changes.
- Operation-hook errors reject the operation. Delivery-hook and formatting errors
  retain pending messages and surface through the initiating operation or run.
- `OnEvent` observes committed outcomes and diagnostic failures without veto or
  rollback. Extend its events as each phase introduces behavior.
- Require positive host-supplied broker capacity limits. SDK delivery limits use
  documented defaults for zero fields and reject negatives; bound rendered output
  separately from message bodies and local operations. Reject overflow without dropping.

## Validation workflow

For each implementation phase, design concrete tests first and obtain independent
test review before coding. Use deterministic fake models and synchronization
gates where runtime integration is involved. Obtain a separate implementation
review afterward and resolve material findings before calling the phase complete.

Task focused tests, relevant race checks, and vet for each phase. Task the repository
build checks when session integration or tool registration changes, and complete
the full checks before the final phase is considered finished. Documentation-only
planning does not require runtime tests or implementation reviews.

## Phase 3: ZenLoop Garden prototype

Phase 3A implements [direct inboxes and durable recovery](agent-messaging-plan/03a-zengarden.md)
through a separate local service and standard-library SDK client. The approved
scope includes service/Valkey restart recovery for live clients, durable operation
results, and process heartbeats with expiry/discard. Configuration remains typed
Go values. See the [service demo and checks](../public/code/04-guides/03-message-broker/01-run-the-message-broker.md).

Phase 3B supplies [remote channel parity](agent-messaging-plan/03b-channels.md)
with a version 1 store and durable shared payloads. Public network
security, client-process restoration, and A2A are outside this local prototype.

## Phase 4: Integrated resource measurements

See the [historical workload and implementation contract](agent-messaging-plan/04-integrated-resource-gate.md).

- Compare messaging disabled, embedded, and through ZenLoop Garden with real provider
  adapters using scripted local HTTP responses and deterministic tools, no inference.
- Measure 1/8/32 idle agents; one and four active agents doing 50 tool rounds with
  4 KiB results; 1 KiB/16 KiB messages; bounded backlogs, bursts and steady traffic;
  and two/eight ZenLoop processes.
- Keep each process's peak, aggregate RSS, idle/active CPU, connections, goroutines,
  allocations, and latency. There is no fixed per-process RAM ceiling.
  Report shared ZenLoop Garden/Valkey resources separately and together with clients.
- Review failures rather than weakening workloads or silently truncating history.
  Queue allocation benchmarks and earlier idle prototypes cover different workloads.

## Phase 6: Declarative teams

Status: deferred. Plan this phase together with agent snapshots because team
definitions, queue memberships, and startup belong in that shared design. The
outline below remains provisional; this is not the next implementation phase.

- Add typed Go and equivalent harness-file queue membership. Provision channels
  explicitly under ordinary ownership, authorization and quota rules, then
  subscribe the declared members.
- Let the root write definitions and explicitly invoke `load_subagents`; use the
  same confined parser, validation, and reference resolution as startup loading.
  Refresh selected recipes atomically for future instances only.
- Batch spawning reuses the existing subagent execution mechanism. Prepare
  all children and queue memberships before starting any child run; failed
  preparation starts none and releases unused resources.
- Production ZenLoop Garden provisioning, A2A task mapping, client-process restoration, and live backend
  migration remain separate future work. Do not add them through messaging tools.

## Future work

- [ ] Let an agent send the same direct message to multiple recipients in one
  call by specifying their agent IDs.
