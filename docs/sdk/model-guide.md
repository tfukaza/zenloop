# Configure a model

Create a provider client for the connection, then select the model the agent will use. The first-agent example shows the smallest version. Run the examples below from the repository root with `OPENAI_API_KEY` set. They make real model requests. [Your first SDK agent](first-agent.md)

## Select a different model

Set `ZENLOOP_MODEL` and `ZENLOOP_NEXT_MODEL` to model IDs your account can use. The example selects both through a single client. It clears the working context and switches the model before starting a second task in the same session.

```sh
go run ./sdk/examples/models
```

[Model selection example source](../../sdk/examples/models/main.go) · [Provider model reference](reasoning-providers.md)

## Request a structured result

Run the structured example to pass a schema to the agent and read the validated result from the completed task.

```sh
go run ./sdk/examples/structured
```

[Structured result example source](../../sdk/examples/structured/main.go) · [Structured results reference](structured-results.md)
