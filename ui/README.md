# Zenloop UI

An optional local SolidJS workspace. Each project is a directory with one `zlc`
worker process; each worker hosts multiple independent sessions in that directory.
Sessions share project files, not conversation histories. Concurrent edits are not
coordinated automatically.

## Build and run

Use Go 1.26+, Node 22.12+ and npm. Build the worker using the ordinary CLI build;
on macOS use the existing signed build to preserve keychain authorization:

```sh
# macOS with an existing signing identity:
ZENLOOP_SIGN_IDENTITY='YOUR CERTIFICATE' scripts/build-macos.sh
# Or, for environment/proxy credentials and development:
go build -o bin/zlc ./code/cli

scripts/build-ui.sh
bin/zlc-ui --project /absolute/path/to/repository
```

Repeat `--project` for additional directories. Without it, enter a directory path
in the UI. `--zlc /path/to/zlc` selects the worker executable; otherwise a sibling
`zlc` is used before searching PATH. `--no-open` prints the one-use startup link
without launching a browser. The server binds a random loopback port by default.
The printed URL authenticates the browser; treat it as a local access credential.

The compiled binary serves the SPA with no Node runtime. Ordinary SDK/CLI builds
and Go tests need no generated frontend assets. The `zenloop_ui` build tag embeds
the generated `web/dist` directory only in the UI build.

## Use

Open a project, create a session, and ask: “Summarize this repository and identify
its main components.” Model, tools, filesystem policy, skills, and credentials
come from the project's existing `.agent/` configuration, just as with `zlc`.
No credentials are entered in the browser. A second session starts an independent
conversation using the same directory. Select retained subagents to read or send
to their conversations. Queued messages and background work are shown separately.

Browser refresh or disconnection does not stop tasks. Stop cancels the current
task, while Close session ends that session's admission. Closing a project or
quitting `zlc-ui` stops its workers and discards in-memory conversations. Only
project paths are restored next time. Restarting a failed project requires closing
and reopening it; messages are never automatically replayed.

This prototype is local and single-user. It does not sandbox tools. Garden,
containers, session restoration, token streaming, queue editing, and IDE features
are deferred. Responses/tool results appear as complete units.

## Development and checks

```sh
go test -race ./ui/...
npm --prefix ui/web ci
npm --prefix ui/web run build
npm --prefix ui/web exec playwright install chromium
npm --prefix ui/web test
```

The Playwright suite uses a scripted API fixture; no provider keys or paid calls
are needed. Go tests exercise the browser authentication boundary, remembered
project paths, worker readiness/EOF shutdown, and private worker proxying.
