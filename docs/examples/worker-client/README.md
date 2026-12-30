# Submit an assignment to a Code worker

The Go client creates a session on an authenticated local worker, submits an
assignment to its root agent, polls the task state, and prints the committed
conversation when the task finishes.

Start a worker using the
[Code worker instructions](../../public/code/03-reference/01-cli.md#serve-a-project).
Set `ZENLOOP_WORKER_URL` to the loopback URL from its readiness message and
`ZENLOOP_WORKER_TOKEN` to the supervisor token. Run from the repository root:

```sh
go run ./docs/examples/worker-client 'Summarize this project'
```

Model and tool settings come from the worker's project configuration.
