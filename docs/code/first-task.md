# Run your first coding task

## Build the CLI

Build the CLI from the repository root and list the available providers.

```sh
mkdir -p bin
go build -o bin/zlc ./code/cmd/zlc
bin/zlc providers
```

## Run a read-only task

Set `OPENAI_API_KEY` and set `ZENLOOP_MODEL` to a model ID your account can use. Start with a task that only needs to read a file. The tool flag selects the reader for this run.

```sh
bin/zlc --client openai --model "$ZENLOOP_MODEL" \
  --tool read --prompt 'Read README.md and summarize this project.'
```

The CLI prints the agent's answer when the task completes. [CLI command reference](usage.md) · [Provider credentials](credentials.md)

## Explore the other interfaces

The optional browser workspace runs one `zlc serve` process per project. Sessions in the same project share files and keep independent conversation histories. [Browser workspace setup](../../code/ui/README.md).

Go applications can use the same harness without launching the CLI. [Embed the coding harness in Go](embedding.md)
