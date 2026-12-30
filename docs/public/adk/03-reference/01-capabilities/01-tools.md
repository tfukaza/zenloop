---
slug: sdk/tool-generation
api: sdk/tool
aliases:
  - sdk/tool-assistant
---

# Tools

A tool gives an agent a function to call. Define a Go type with a typed `Run` method and generate its adapter. The ADK validates model arguments before calling the tool and validates its output before returning it to the model. The host chooses the tool instance and its dependencies.

Direct tools are available on the first model request. Deferred tools become callable after the agent [loads or retrieves them](02-deferred-tool-discovery.md). The provider receives the argument schema in the tool definition alongside the prompt.

## Tool APIs

| API | Behavior |
| --- | --- |
| `<Type>Name`, `<Type>Description` | Name and static guidance. Declare both as string constants. |
| `Run(tool.Context, Input) (Output, error)` | Implements the tool. Input and output describe object-shaped JSON. |
| `zenloop-toolgen` | Derives schemas and generates the `tool.Tool` adapter. |
| `Agent.Tools` / `Agent.DeferredTools` | Registers an instance for immediate exposure, provider or client retrieval, or explicit client discovery. |
| `ConfigureDefinition` / `Describe` | Optional hooks for definition customization and per-request descriptions. |

## Declare a tool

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

Add `fmt` and the `github.com/tfukaza/zenloop/sdk/tool` import to the package. The constants can reuse imported constants or a raw multiline string. Use a pointer receiver when an instance owns shared state, and the same receiver method set for any hooks.

Register the generated implementation with the agent after generation. Tool struct fields belong to the host. The model supplies only the fields of `TemperatureInput`.

```go
root.Tools = []tool.Tool{ToFahrenheit{}}
```

## Build workflow

Add one directive in a handwritten `generate.go` in each package containing tools:

```go
//go:generate go run github.com/tfukaza/zenloop/sdk/cmd/zenloop-toolgen .
```

Run generation explicitly, then compile and test:

```sh
go generate ./...
go test ./...
go build ./...
```

From the ZenLoop repository root, use both package patterns to cover the Code and SDK modules. Pass `-check` to verify committed output without writing, as CI does.

```sh
go run ./sdk/cmd/zenloop-toolgen ./... ./sdk/...
go run ./sdk/cmd/zenloop-toolgen -check ./... ./sdk/...
```

Generation scans whole packages, supports multiple tools per file and test-only tools, and writes deterministic `zz_tools_gen.go` adapters plus separate test artifacts. Commit these files. Consumers build normally without installing or running the generator. `go build` does not run generation automatically.

Generated methods implement `tool.Tool`: `Definition` returns fresh schemas; `Execute` decodes arguments, calls `Run`, and encodes the result. Do not edit or implement those methods on tool types. Generation can bootstrap missing output and replace stale output that no longer compiles. Invalid selected packages prevent all writes; unrelated handwritten files are never overwritten.

## Schema conventions

Ordinary tools require no handwritten schema. The generator derives schemas from object-shaped Go inputs and outputs. Structs, string-keyed maps, named types, aliases, nesting, pointers, slices, and arrays are supported. JSON tags control names and excluded fields. `omitempty` and `omitzero` mark optional fields; omission and nullability are different concepts. Pointers and nil collections retain their JSON null behavior. Root successful results must be objects.

Derived schemas reject recursive types, embedded fields, interfaces, byte collections, and custom JSON/text marshalers. Such types can use `ConfigureDefinition` to supply their complete object schemas instead; registry registration validates the supplied schemas and invocation validates the actual JSON wire values. Integer bounds follow the target architecture; regenerate when changing between 32-bit and 64-bit targets. Tool declarations, hooks, and wire types must be build-independent in this version; platform-specific implementation helpers are allowed.

### Optional constraints

Some tool contracts need additional argument rules. These are optional, not common requirements for every tool. Use `description` for field guidance and comma-separated `schema:"key=value"` entries for numeric bounds (`minimum`, `maximum`, `multipleOf`), string lengths (`minLength`, `maxLength`), collection sizes (`minItems`, `maxItems`), `uniqueItems`, string `enum` values separated by `|`, and `nullable=false`. Unknown, repeated, or incompatible constraints fail generation.

Integer schemas advertise the range of their Go type. `minimum=none` or `maximum=none` removes that derived bound from the schema, for example `schema:"minimum=1,maximum=none"` for a positive count with no advertised ceiling. Decoding still rejects values outside the Go type.

### Explicit schemas in Go

For contracts beyond derived shapes, implement `ConfigureDefinition(d *tool.Definition)` and assign `d.Parameters` and `d.OutputSchema` using ordinary Go schema values. Each assigned value is the complete object-root schema for that side, rather than an implicit merge with derived field constraints. No ZenLoop-specific comment directives are needed. Document-local JSON Pointer references are supported; external schema loading is rejected.

Registry registration validates and snapshots these runtime schemas. The generator checks the method signature but does not execute application methods or evaluate their returned values. Changes to a schema override take effect when the application is rebuilt; they do not require regenerated adapters.

## Runtime-dependent definitions and descriptions

Optional `ConfigureDefinition(d *tool.Definition)` customizes the fresh base definition every time `Definition()` is evaluated. This is appropriate when available capabilities or schemas depend on runtime configuration. It is not called once per instance: avoid I/O, keep configuration stable after registration, and synchronize shared captures. Registry registration freezes the resulting schemas. Hook modifications remain subject to runtime validation.

Optional `Describe(ctx tool.DescriptionContext) (string, error)` becomes the per-request description callback after definition customization. It sees the current owned agent snapshot; `ctx.Agent` may be nil outside an agent task. Honor cancellation. Errors prevent generation of the model response; an empty description suppresses static guidance. The callback does not run during registration.

Hooks must be accessible through the same receiver method set as `Run`. A value-receiver `Run` cannot silently opt into a pointer-only hook.

Root `json.RawMessage` inputs or outputs require a definition hook with explicit schemas. They pass through without double encoding. Use this for truly runtime-shaped data, such as a configured structured-result contract.

## Tool results

`Run` may return valid partial data with an error. Generated adapters preserve both. Use an output pointer when failures should return no data: `nil, err` represents that outcome. A nil successful root result is invalid. Argument validation, result validation, panic recovery, and cancellation handling remain at the runtime registry boundary. Invalid output is discarded, and private panic details are not exposed.

Schema derivation runs during generation; ordinary JSON encoding and runtime data validation still execute in the application. Existing execution-policy wrappers, agent binding, and transparent tool decorators continue using `tool.Tool`. Tools must honor context cancellation and permit concurrent calls or synchronize their state. Session filesystem handles are session-owned and must not be closed by tools.

## Run the complete example

The example asks an OpenAI model to convert 22 Celsius. It also uses `Describe` to tell the model how many decimal places the configured tool returns.

[Read the runnable Go example](../../../../../sdk/examples/tools/main.go).

<!-- go:example -->
