# Add a tool

Declare a tool in Go, generate its adapter, and add its value to an agent. Use a description callback when the model’s guidance depends on runtime configuration.

See [tool generation](tool-generation.md), [tools](tools.md), and [your first SDK agent](first-agent.md).

## 1. Declare the tool

Keep the tool’s name and description first, then its input, output, and `Run` method. This example converts a temperature and lets the host choose the number of decimal places.

<!-- go:tool-definition -->

`ToFahrenheitName` supplies the name the model calls. `ToFahrenheitDescription` supplies the static guidance. Use a multiline raw string, or concatenate imported string constants with local text. The generator matches `<Type>Name` and `<Type>Description` to the tool type and requires both to be string constants. No metadata comments are needed.

`TemperatureInput` describes model-supplied arguments. `TemperatureOutput` describes the result returned to the model. `DecimalPlaces` is a host setting on the tool instance, so the model cannot set it through its arguments. `Run` receives cancellation through `tool.Context` and returns a typed result or an error.

A tool can live in its own Go file, or share a file with other small tools in the same package.

## 2. Generate the adapter

Add this directive once in a handwritten Go file in the package:

```go
//go:generate go run github.com/tfukaza/zenloop/sdk/cmd/zenloop-toolgen .
```

Then run:

```sh
go generate ./...
```

The generator creates `Definition` and `Execute` methods, derives JSON schemas from the input/output types, and handles JSON decoding and encoding. Commit the generated files with your source. See [tool generation](tool-generation.md) for schema customization and build checks.

## 3. Add the tool to an agent

Pass a configured instance in `Agent.Tools`. Here `m` is the provider model already created by your application:

```go
root := &sdk.Agent{
    Name: "assistant",
    Parameters: agentctx.AgentParameters{
        Model: m,
        SystemPrompt: "Use the conversion tool for temperature calculations.",
    },
    Tools: []tool.Tool{
        ToFahrenheit{DecimalPlaces: 1},
    },
}
```

To add more tools, include more values in that slice. The caller chooses which capabilities an agent receives.

## 4. Optional: compute the description with a callback

Implement `Describe` on the same tool type when its guidance depends on runtime settings. This callback includes the instance’s configured precision:

<!-- go:tool-description -->

The generator binds `Describe` as the tool’s description callback. Before each model request, its return value replaces the static description. With `DecimalPlaces: 1`, the model sees “Decimal places: 1. Include the unit.” With `DecimalPlaces: 2`, it sees the corresponding guidance for two places. The tool’s execution uses the same setting.

The callback receives `tool.DescriptionContext`. Check `ctx.Err()` to honor cancellation; `ctx.Agent` supplies the current agent snapshot when available and may be nil outside a task. An error prevents the model request, and an empty returned string removes the description. Registration does not invoke the callback.

Without `Describe`, the static comment description is used. This complete example includes the optional callback. Treat registered tool configuration as immutable; configure a new instance when changing settings. See [runtime configuration](runtime-configuration.md) for applying updates and [callbacks](callbacks.md) for callback contracts.

## Run the complete example

The program connects the tool to a real OpenAI model and asks it to convert 22 Celsius. It includes credential configuration, session setup, and cleanup.

[Read the runnable Go example](../../sdk/examples/tools/main.go).

<!-- go:program -->
