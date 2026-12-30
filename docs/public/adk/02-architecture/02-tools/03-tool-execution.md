---
slug: sdk/architecture/tool-execution
---

# Tool execution

A model can request one or more tools in one response. The ADK schedules calls to application tools and to MCP tools on ZenLoop-managed connections. When the provider connects directly to an MCP server, the provider runs those calls.

## Foreground calls

Foreground is the default. The ADK runs calls from the same response concurrently up to the agent's configured limit. Calls can finish in any order. The ADK records their results in request order and waits for the whole batch before making another model request.

## Background calls

<!--[![Two programmers sword-fight in the hallway while their code compiles.](https://imgs.xkcd.com/comics/compiling.png)](https://xkcd.com/303/)-->

Background execution lets the agent move on while a long operation, such as a test suite, runs. The application can configure an eligible tool to always run in the background or let the model choose per call.

Background tool calls return immediately with a **work handle**, which the agent can use to check the status or cancel the tool. The ADK delivers the completed result into the context window at next available turn end. A tool can let the model choose how long a background call lives. Task-scoped work is canceled when its launching task ends. Session-scoped work can continue across tasks until the session closes. The former can be useful for example when running a throwaway test server that is only needed for the current task to ensure it is killed off afterward.

## Scripted calls

If the application enables the Python execution tool, the model can send a script as one tool call. The script can inspect the tools available through the bridge, call them by name, and use structured results as inputs to later calls. For example, it can find files, read a few in parallel, and print a short summary. Loops, branching, and error handling run inside the script, so these decisions take no additional model requests.

An isolated backend runs the script. ZenLoop Code's Docker backend starts a fresh offline container for the invocation, and changes to the mounted workspace persist. The bridge lists the permitted tools and their schemas, validates arguments, and checks the agent's permissions before invoking a tool. Implementations run with the permissions of the bridge host or tool worker.

```mermaid
flowchart LR
accDescr: The agent calls the Python tool. The script sends arguments through the bridge to permitted tools, uses their results locally, and returns one result to the agent.
    Agent[Agent] -->|Script| Python[Python sandbox]
    Python <-->|Arguments and results| Bridge[Tool bridge]
    Bridge <-->|Permitted calls| Tools[Tool implementations]
    Python -->|Script result| Agent
```

Bridge calls wait for their results. A script can overlap independent calls with threads, subject to the bridge's concurrency limits. When the script exits, the bridge cancels any outstanding calls and waits for them to finish. The conversation records the outer Python call and its result, including what the script prints. Intermediate tool results stay within the script unless it includes them in its output.

[Python tool call examples](../../../code/03-reference/03-tools/03-command-sandboxing.md#python-tool-calls)
