# Embed the coding harness in Go

code.Config describes startup configuration and code.Bindings supplies host resources, model resolution, and implementations. BindSession produces SDK setup without making a model request. Construct the SDK session explicitly after binding. Import code/yaml only when file discovery is wanted; the typed harness does not load YAML implicitly.

[Read the runnable Go example](../../code/examples/harness/main.go).

<!-- go:example -->

See the [configuration API guide](configuration.md).
