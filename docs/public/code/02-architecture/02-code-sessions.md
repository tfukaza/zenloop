---
slug: harness/architecture/sessions
---

# Code sessions

A Code session runs a resolved project agent and keeps its conversation. After a task finishes, a follow-up can use the same history. Two sessions in the same project can work on different tasks while reading and editing the same checkout.

## CLI and browser sessions

The CLI can launch a standalone session for an assignment. The browser workspace connects to a Code backend for the project, and that backend can host several sessions. Each session has its own conversation, even when sessions use the same agent definition and provider connection.

## Shared project files

Both sessions work in the same checkout. If one session edits a file, another can see the change when it next reads that file. Only the session that made the edit carries the tool call and result in its history. A review session can inspect the edited file, and its conversation will record the read it performed.

```mermaid
flowchart TD
accDescr: Two sessions keep separate histories and work with the same project files.
    A["Session A<br/>History A"] --> Project[Project files]
    B["Session B<br/>History B"] --> Project
```

## Saved work

The browser backend saves sessions automatically. Standalone CLI runs can opt into saving. Code groups saved sessions by project and stores their history and the configuration needed to resume. On restore, Code reconnects the saved session to its project bindings and waits for a new assignment. Any file changes the agent made before an interruption remain on disk.

[Save and continue a session](../03-reference/01-cli.md#save-and-continue-a-session)
