---
slug: harness/architecture/command-sandboxes
---

# Command sandboxes

A command sandbox puts a boundary around one Bash or Python invocation while the agent loop stays in the Code process. Code uses host tools by default. The application selects a sandbox backend and enables Python explicitly.

## What runs inside

The Docker backend creates a fresh offline container for each call. The process can read and write the mounted workspace. Workspace changes survive the call, so the next invocation can use files it produced. The container's temporary files and processes are removed with it.

## What runs across the bridge

Python can call tools the application explicitly exposes through a bridge. The script sends arguments to the tool and receives its result. The tool implementation runs in the Code host with its own permissions. For example, a Go tool can look up a record using a credential kept in the host process and return just the selected fields.

```mermaid
flowchart LR
accDescr: Code starts a fresh offline container for a command. Python in the container can call approved tools through a bridge. The tools run in the Code host and the command has its own workspace mount.
    Code[Code host] --> Container[Fresh offline container]
    Container --> Workspace[Mounted workspace]
    Container <-->|Python tool calls| Bridge[Host tool bridge]
    Bridge --> Tools[Approved host tools]
```

[Command sandbox configuration](../../03-reference/03-tools/03-command-sandboxing.md)
