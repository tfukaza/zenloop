# Embed the Code harness

This Go program binds the default Code tools to an OpenAI model with
`code.BindSession`, starts an SDK session, and prints the model's suggested steps
for reviewing a small Go project. It uses the process working directory.

From the repository root, make an `OPENAI_API_KEY` available and run:

```sh
go run ./docs/examples/harness
```

The example makes a live inference request with `gpt-6.1-sol`. See
[project configuration](../../public/code/03-reference/02-project/01-project-configuration.md)
for Go and YAML configuration.
