# Work with a session

The first-agent example shows how to start a task, wait for a result, and close the session. Run the examples below from the repository root with `OPENAI_API_KEY` set. They make real model requests. [Your first SDK agent](first-agent.md)

## Observe progress

Run the progress example to watch work change while the session is active. It observes session events and also waits for the task result.

```sh
go run ./sdk/examples/progress
```

[Progress example source](../../sdk/examples/progress/main.go) · [Session lifecycle reference](agent-lifecycle.md)

## Inspect the conversation

Run the history example to inspect the messages retained by a completed task. For a session that needs context compaction, use the compaction reference to select a policy and enable it on the session.

```sh
go run ./sdk/examples/history
```

[History example source](../../sdk/examples/history/main.go) · [Context compaction reference](compaction.md)

## Run background work

The background example starts a file read from the host and waits for it using the work handle. It prints the result, then starts a separate task for the agent.

```sh
go run ./sdk/examples/background
```

[Background example source](../../sdk/examples/background/main.go) · [Background work reference](background-work.md)

## Observe lifecycle callbacks

The callbacks example logs events after model calls and after the task completes. Use this pattern to observe outcomes at explicit execution boundaries.

```sh
go run ./sdk/examples/guide-callbacks
```

[Callbacks example source](../../sdk/examples/guide-callbacks/main.go) · [Agent callbacks reference](callbacks.md)

## Update a running session

The update example opens an idle session, submits a configuration update, and waits for it to apply before starting the first task.

```sh
go run ./sdk/examples/update
```

[Update example source](../../sdk/examples/update/main.go) · [Runtime configuration reference](runtime-configuration.md)
