# Send a message through the Code broker

The Go client registers a sender named `docs-review-lead`, sends an instruction
to the agent's inbox in namespace `demo`, and asks the agent to use that message
to produce a deployment checklist.

Start a local broker using the
[service guide](../../public/code/04-guides/03-message-broker/01-run-the-message-broker.md).
From the repository root, set `OPENAI_API_KEY` and run:

```sh
BROKER_SOCKET=/path/to/broker.sock go run ./docs/examples/broker
```

The program makes a live inference request with `gpt-6.1-sol`. Run one instance
per broker namespace because the sender uses a fixed name.
