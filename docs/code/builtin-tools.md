# Try the built-in tools

Enable only the tools required by the workflow. File operations, search, editing, and command execution have different result and error contracts. Use paginated results as documented rather than assuming a whole file or search result fits one response. Relative and absolute paths use process permissions; tool selection is not a security boundary.

[Read the runnable Go example](../../sdk/examples/files/main.go).

<!-- go:example -->

See the [default coding tools and their contracts](coding-tools.md).
