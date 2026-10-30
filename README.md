# Zenloop

An agent SDK written in Go.

## Goal

Most agent SDKs are Python or TypeScript. They are convenient, but they carry an interpreter, a large
dependency tree, and a runtime that is hard to make small. Zenloop is a Go SDK with two commitments:

1. **Resource efficiency is a measured goal, not a side effect.** Startup time, resident memory, CPU per
   turn, per tool call, and per streamed event, request bytes on the wire, processes, threads, file
   descriptors, and retained disk are tracked against the other harnesses on every change. The yardstick is
   the `bench/` submodule (see below). A single static binary with no runtime spin-up is the baseline.

2. **The context window is an explicit, programmable object.** Other SDKs hide the window and leave the
   developer with prompts and skills as the only control surface. Zenloop exposes hooks and APIs at every
   point where bytes enter or leave the window:
   - what gets appended per turn and per tool result, and how long each message is retained;
   - tool-result policy: pass through, truncate, spool to disk and replace with a pointer, or summarise;
   - compaction triggers and strategies, with the trigger size and cost visible to the caller;
   - prompt-cache prefix stability, so the caller can keep the cached prefix intact on purpose;
   - inspection of the exact request that is about to go on the wire, with the ability to rewrite it.

   Code is the control surface. Prompts and skills sit on top of it, not in place of it.

Compactness follows from Go: small code, few dependencies, one binary.

## Benchmark

`bench/` is a git submodule pointing at
[agent-harness-resource-bench](https://github.com/tfukaza/agent-harness-resource-bench): a fake-LLM arena
that measures harness overhead for Google ADK, LangGraph, Pydantic AI, Vercel AI SDK, OpenAI Codex SDK,
and the Claude Agent SDK. Zenloop will be added as a seventh harness and tracked on every scenario.

```sh
git submodule update --init
cd bench && cat README.md   # setup and run instructions
```

Reports worth keeping live in `bench/reports/`.

## Status

Pre-code. This document and the benchmark baseline are the first commits.
