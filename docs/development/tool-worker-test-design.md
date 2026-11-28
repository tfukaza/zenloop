# Tool worker test design

Status: independent pre-implementation test-design review, November 15, 2026.
The API is `Dial(ctx, ClientConfig{Endpoint, TLS, Tools})`, `Client.Tools()`,
`Client.Close(ctx)`, and `Client.Execution(ctx, id)`. A client owns one logical
worker session. No Bind API or remote annotation is required.

## Fixtures and boundaries

Use external-package tests against real TCP gRPC servers with generated ephemeral
CA and leaf certificates. Each test owns its listener, server, client, temp workspace,
and bounded cleanup contexts. One helper generates certificates, not expected
application behavior. Use separate client/server leaf keys and distinct EKUs.
Server identity: DNS `tool-worker.test`; authorized application URI:
`spiffe://zenloop.test/app`. A trusted unauthorized application has URI `/other`.
Use channels for entered/release/completed gates; never settling sleeps. Store
handler counters atomically. Test worker goroutines return errors through channels.

Pure protocol tests may use the generated internal RPC client to send requests
that public proxies deliberately prevent. They must still traverse server validation.
An authenticated adversarial test server tests host validation independently of
worker validation. Separate tests of both validators are essential.

## Authentication and authorization

- Valid CA, hostname, clientAuth certificate, and allowed URI: Dial succeeds and
  a counter tool executes exactly once.
- Missing client certificate, unrelated client CA, expired leaf, wrong hostname,
  unrelated server CA, and trusted unauthorized URI: Dial fails; tool counter stays
  zero. Assert a finite context bounds failure, not exact TLS error wording.
- Present the worker serverAuth-only certificate as a client: rejection and zero
  calls. Also test a trusted clientAuth leaf with worker URI rather than app URI:
  an allowed CA alone must not confer application authority.
- Register `read` and `danger`; configure client with `read` only. Raw Execute of
  `danger` fails without entering its handler. A second authorized identity cannot
  execute, inspect, or close the first identity's active session, even with its ID.
- Health readiness and all application RPC paths must apply identity checks;
  successful unauthenticated TCP connection is not a readiness success.

## Contracts, placement, and ownership

- Give local and worker implementations the same definitions but different
  execution counters/results. Invoke Client.Tools through tool.Registry: only
  worker execution occurs; local implementation counter remains zero.
- Run ordinary read/write/shell tools directly and remotely in distinct temp
  directories initialized identically. Compare parsed JSON fields and file contents,
  never timestamps, generated IDs, or absolute path strings.
- Input/output schema differences and missing requested tool cause Dial failure
  before any tool executes. Reordered object keys produce agreement; different
  required constraints do not. Extra registered tools confer no capability.
- A local dynamic description callback runs on the application and remains usable;
  it is neither serialized nor invoked on the worker. Scheduling decoration is
  preserved on the host; business arguments reaching the worker omit scheduling
  fields. Exercise ModelChoice with background=true through a real SDK session.
- Mutate the original Tools slice, schema maps, and returned Tools slice after
  Dial; the established client's tools and validation remain unchanged.
- Context probe reports nonnil local Files, correct worker working directory,
  deadline/cancellation, and local IDs; Agent, Work, and Clients are absent. Give
  host context distinctive values so accidental context forwarding is detectable.

## Validation and execution outcomes

- For input schema requiring integer n in [1,3], accept 1; reject missing n, 4,
  string n, unknown field, malformed JSON, trailing second value, and array root.
  Invalid inputs must never enter the worker handler; bypass proxy using raw RPC.
- Return valid `{text:"partial"}` plus tool error; client receives both data and
  a recognizable tool-error category. An error without data also survives.
- Adversarial server returns wrong output type, malformed JSON, or two values;
  public proxy rejects them even if worker-side validation would normally catch it.
- Schema-valid arguments/results of 1 MiB pass; 1 MiB+1 fail. Construct exact byte
  lengths independent of production limit helpers. Oversized arguments never run;
  oversized results report execution failure without repeating side effects.
- Block four handlers on release channels and observe four entered notifications.
  A fifth request is rejected before handler entry. Release and prove a later call
  succeeds. Concurrent final slot claims must not exceed the configured bound.
- With a small configured execution-count cap (e.g. 3), three distinct accepted
  IDs execute; the next does not. Check the documented default is 4096 separately
  through behavior/config resolution, without 4096 expensive shell launches.
- Configure a short deadline; handler waits for ctx.Done and signals observation.
  Client gets deadline failure, handler exits, and capacity becomes available.

## Cancellation, sessions, and uncertain outcomes

- Cancel a blocked call and require worker observation and completion. Closing the
  client cancels running handlers, releases the active session, and is idempotent.
  A cleanup wait timeout must not discard ownership or prematurely admit another
  session while old calls remain active.
- Shell launches a child in the same process group. Child reports readiness through
  an owned pipe/socket; cancel after readiness and assert both owned processes exit.
  Bound cleanup and reap children. Do not claim process-group killing stops
  deliberately escaped daemons; Compose teardown supplies container cleanup.
- While one client owns a session, second Dial is rejected; after successful Close
  another client can open. Old proxies cannot execute against the new session.
- Stop the server, restart a fresh instance at the same address with the same
  identity, and reconnect the transport. Old session calls report lost session;
  no implicit OpenSession, workspace replay, or execution replay occurs.
- Send identical raw execution ID twice concurrently with first handler blocked:
  exactly one entry and duplicate rejection. Repeat after completion; still one.
  Reuse the ID with changed arguments or tool name: reject, never execute anew.
- Inject response loss after a mutation handler has appended one unique line and
  signaled completion, but before any response bytes reach the client. Require
  uncertain-outcome error carrying execution ID; reconnect and query that ID's
  terminal status. Independently read the file: exactly one line. Count server
  handler entries and client RPC attempts so silent replay cannot hide behind a
  last-write-wins mutation. After worker restart, unknown status must not imply
  that the mutation never occurred.
- Invalid/rejected calls and duplicate IDs must not consume execution slots in a
  manner that permits replay or destroys accepted-call history. Specify accepted
  versus rejected counting before implementation and assert that distinction.

## Generator migration

Retain existing generator fixture coverage. For every migrated built-in schema,
compare normalized generated definitions with a frozen pre-migration fixture or
independently enumerated constraints; do not compare two outputs of the new code.
Keep required/nullability, additionalProperties, integer bounds, enum, and output
constraints intact. Exercise raw JSON tools whose schemas formerly came from files.
Verify ordinary documentation rewording and gofmt leave generated behavior stable.
Verify ConfigureDefinition Go-schema changes invalidate generation only where
statically generated output actually changes; runtime method values are not a
promise of static generation freshness. Registration must validate those schemas.
Run the generator's -check mode and existing examples after migration. Remove
custom directive parsing/usages; do not introduce an annotation for remote support.

## Real SDK and Docker Compose acceptance

Run two runtime containers only: SDK application and worker. The application uses
an assertion-driven scripted model, not a paid provider. Its sequence requests a
write with a unique token, shell append, read, then final answer. Every model request
checks prior tool results and fails on unexpected extra calls. Independently assert
worker-volume file contents, including the unique token, so printed success alone
cannot pass. Include a worker-only initial marker to detect accidental local tools.

Give only the application a unique secret sentinel environment value and client
private-key mount. Worker shell checks sentinel absence and app-key mount absence;
assert the shell result, not merely the model's prose. Inspect service mounts and
network membership in addition to filesystem probes. The worker's own server key
may be accessible to its tools; it must never authorize application-client RPCs.
No Docker socket, shared application directory, provider keys, or CA signing key
is mounted into the worker. Root filesystems are read-only, users nonroot, ports
unpublished, and the worker is attached only to the internal network. No app listener
or reciprocal host bridge is implicitly added.

Generate certs on the host, run Compose with exit-code-from application, capture
bounded diagnostics on failure, and always down volumes/orphans using a unique
project name. Docker CI must execute this test, not silently skip missing runtime.
Offline Go tests may skip only the explicitly opt-in Docker integration case.

## Review decisions and implementation cautions

The proposed test boundaries are sufficient to start implementation, with these
material refinements required: adversarial-host-output tests separate from worker
validation; distinct same-CA wrong-role identity tests; a non-idempotent append
fixture for uncertain mutations; direct-vs-remote execution counters; host scheduling
and dynamic-description preservation; independent pre-migration schema expectations.

OpenSession response loss also needs explicit cleanup semantics. A failed Dial must
not return a usable client; if session allocation outcome is uncertain, errors and
recovery documentation must identify that restarting the worker may be necessary.
Do not claim automatic orphan reclamation without a lease/acknowledgment protocol.
No automatic lease is required for this milestone.

A mismatched contract must not reserve the worker permanently. Server restart and
client-close races need gate-based tests rather than delay-based assertions.
Persistent workspace files intentionally survive logical session closure; tests
must not assert workspace deletion or tenant isolation. Worker-owned Go callbacks
are trusted code that must honor cancellation; no test can prove arbitrary Go
handlers can be forcefully terminated in-process.
