---
layout: ../../../layouts/Docs.astro
title: "Tool authoring and generation"
---

# Tool authoring and generation


Define Go structs with metadata constants with typed Run methods, generate their adapters, and register their values directly. Optional schema rules and runtime hooks are used only when a tool needs them.

## Detailed contract and examples

## Defining tools with generated adapters

Define tools as Go structs with metadata constants with typed `Run` methods. Register their values directly in `Agent.Tools`. A package can contain any number of tools, grouped into files by responsibility. There is no global registration or package initialization.

```go
const (
    ToFahrenheitName = "to_fahrenheit"
    ToFahrenheitDescription = `Convert a temperature from Celsius to Fahrenheit.
Use this when reporting a temperature in Fahrenheit.`
)

type ToFahrenheit struct{}

type TemperatureInput struct {
    Celsius float64 `json:"celsius" description:"Temperature in Celsius."`
}

type TemperatureOutput struct {
    Text string `json:"text"`
}

func (ToFahrenheit) Run(ctx tool.Context, input TemperatureInput) (TemperatureOutput, error) {
    if err := ctx.Err(); err != nil { return TemperatureOutput{}, err }
    return TemperatureOutput{Text: fmt.Sprintf("%.1f F", input.Celsius*9/5+32)}, nil
}
```

Declare package-level string constants named `<Type>Name` and `<Type>Description`. The generator associates them with the tool type, including when they live in another file in the same package. Raw string literals support multiline descriptions. Imported string constants and constant concatenation are supported. Variables and function calls are rejected. Metadata constants must be declared in build-independent files, just like the tool type. For example, `ToFahrenheitDescription = guidance.TemperatureConversions + "\nInclude the unit."` can reuse an exported string constant from an imported guidance package. No name or description comment is required. Input and output types come from `Run`; their names are unrestricted. Fields on the tool struct hold host dependencies and configuration, not model arguments. Use a pointer receiver for tools whose identity or synchronized state must remain shared. Value receivers register as `ToFahrenheit{}`; pointer receivers register as `&LookupOrder{Store: orders}`.

```go
root.Tools = []tool.Tool{ToFahrenheit{}, builtin.ReadFile{}, builtin.Search{}}
```

## Build workflow

Add one directive in a handwritten `generate.go` in each package containing tools:

```go
//go:generate go run github.com/tfukaza/zenloop/cmd/zenloop-toolgen .
```

Run generation explicitly, then compile and test:

```sh
go generate ./...
go test ./...
go build ./...
```

For this repository, `sh scripts/generate-tools.sh` covers the root and nested modules. `sh scripts/generate-tools.sh -check` verifies committed output without writing. The command also accepts package patterns directly:

```sh
go run ./cmd/zenloop-toolgen ./...
go run ./cmd/zenloop-toolgen -check ./...
```

Generation scans whole packages, supports multiple tools per file and test-only tools, and writes deterministic `zz_tools_gen.go` adapters plus separate test artifacts. Commit these files. Consumers build normally without installing or running the generator. `go build` does not run generation automatically.

Generated methods implement `tool.Tool`: `Definition` returns fresh schemas; `Execute` decodes arguments, calls `Run`, and encodes the result. Do not edit or implement those methods on tool types. Generation can bootstrap missing output and replace stale output that no longer compiles. Invalid selected packages prevent all writes; unrelated handwritten files are never overwritten.

## Schema conventions

Ordinary tools require no handwritten schema. The generator derives schemas from object-shaped Go inputs and outputs. Structs, string-keyed maps, named types, aliases, nesting, pointers, slices, and arrays are supported. JSON tags control names and excluded fields. `omitempty` and `omitzero` mark optional fields; omission and nullability are different concepts. Pointers and nil collections retain their JSON null behavior. Root successful results must be objects.

Derived schemas reject recursive types, embedded fields, interfaces, byte collections, and custom JSON/text marshalers. Such types can use `ConfigureDefinition` to supply their complete object schemas instead; registry registration validates the supplied schemas and invocation validates the actual JSON wire values. Integer bounds follow the target architecture; regenerate when changing between 32-bit and 64-bit targets. Tool declarations, hooks, and wire types must be build-independent in this version; platform-specific implementation helpers are allowed.

### Optional constraints

Some tool contracts need additional argument rules. These are optional, not common requirements for every tool. Use `description` for field guidance and comma-separated `schema:"key=value"` entries for numeric bounds (`minimum`, `maximum`, `multipleOf`), string lengths (`minLength`, `maxLength`), collection sizes (`minItems`, `maxItems`), `uniqueItems`, string `enum` values separated by `|`, and `nullable=false`. Unknown or incompatible constraints fail generation.

### Explicit schemas in Go

For contracts beyond derived shapes, implement `ConfigureDefinition(d *tool.Definition)` and assign `d.Parameters` and `d.OutputSchema` using ordinary Go schema values. Each assigned value is the complete object-root schema for that side, rather than an implicit merge with derived field constraints. No Zenloop-specific comment directives are needed. Document-local JSON Pointer references are supported; external schema loading is rejected.

Registry registration validates and snapshots these runtime schemas. The generator checks the method signature but does not execute application methods or evaluate their returned values. Changes to a schema override take effect when the application is rebuilt; they do not require regenerated adapters.

## Runtime-dependent definitions and descriptions

Optional `ConfigureDefinition(d *tool.Definition)` customizes the fresh base definition every time `Definition()` is evaluated. This is appropriate when available capabilities or schemas depend on runtime configuration. It is not called once per instance: avoid I/O, keep configuration stable after registration, and synchronize shared captures. Registry registration freezes the resulting schemas. Hook modifications remain subject to runtime validation.

Optional `Describe(ctx tool.DescriptionContext) (string, error)` becomes the per-request description callback after definition customization. It sees the current owned agent snapshot; `ctx.Agent` may be nil outside an agent task. Honor cancellation. Errors prevent generation of the model response; an empty description suppresses static guidance. The callback does not run during registration.

Hooks must be accessible through the same receiver method set as `Run`. A value-receiver `Run` cannot silently opt into a pointer-only hook.

Root `json.RawMessage` inputs or outputs require a definition hook with explicit schemas. They pass through without double encoding. Use this for truly runtime-shaped data, such as a configured structured-result contract.

## Results, errors, and ownership

`Run` may return valid partial data with an error. Generated adapters preserve both. Use an output pointer when failures should return no data: `nil, err` represents that outcome. A nil successful root result is invalid. Argument validation, result validation, panic recovery, and cancellation handling remain at the runtime registry boundary. Invalid output is discarded, and private panic details are not exposed.

Schema derivation runs during generation; ordinary JSON encoding and runtime data validation still execute in the application. Existing execution-policy wrappers, agent binding, and transparent tool decorators continue using `tool.Tool`. Tools must honor context cancellation and permit concurrent calls or synchronize their state. Session filesystem handles are session-owned and must not be closed by tools.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/tool/).


## Continue reading

- [Your first SDK agent](/docs/sdk/first-agent/)
- [Define and add tools](/docs/sdk/tool-assistant/)
- [Build a team of agents](/docs/sdk/agent-team/)
- [Sessions, agents, definitions, and tasks](/docs/sdk/runtime/)
- [Lifecycle, scheduling, and cancellation](/docs/sdk/lifecycle/)
- [Models and provider adapters](/docs/sdk/models/)
- [Messages, history, and transcripts](/docs/sdk/history/)
- [Tools and execution](/docs/sdk/tools/)
- [Skills](/docs/sdk/skills/)
- [Subagents and retained work](/docs/sdk/subagents/)
- [Background work](/docs/sdk/background/)
- [Callbacks and events](/docs/sdk/callbacks/)
- [Runtime configuration and capability policy](/docs/sdk/configuration/)
- [Context management and compaction](/docs/sdk/context/)
- [Structured results](/docs/sdk/results/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [Messaging interfaces and delivery](/docs/sdk/messaging/)
- [SDK package and API index](/docs/sdk/api/)
- [Native decision models](/docs/decisions/)
- [Image input](/docs/images/)

