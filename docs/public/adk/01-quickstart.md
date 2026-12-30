---
slug: sdk/first-agent
start: true
---

# Quickstart

Use [Go 1.26 or later](https://go.dev/doc/install) and an [OpenAI API key](https://platform.openai.com/api-keys).

## Set up the project

```sh
mkdir zenloop-quickstart
cd zenloop-quickstart
go mod init zenloop-quickstart
go get github.com/tfukaza/zenloop/sdk@main
export OPENAI_API_KEY='your-api-key'
```

## Run an agent

Save the program below as `main.go`.

[Go source](../../../sdk/examples/first-agent/main.go)

<!-- go:source -->

```sh
go mod tidy
go run .
```

The program sends one request to OpenAI and prints the agent’s reply.
