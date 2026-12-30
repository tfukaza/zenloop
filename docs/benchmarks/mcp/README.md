# MCP measurements

## Historical measurements

CLI binaries in an earlier measurement on the M4 Mac (darwin/arm64) were 29,827,106
bytes without MCP and 32,581,474 bytes with `zenloop_mcp`: a 2,754,368-byte increase.
A single-sample stdio benchmark measured retained host Go heap deltas of roughly
103 KB, 1.53 MB, and 14.41 MB for 0, 100, and 1,000 remote tools, respectively,
including five helper adapters. Allocation traffic was roughly 0.54 MB, 12.10 MB,
and 115.79 MB. These measurements include schema compilation and client catalogs,
exclude the external server process, and are not memory guarantees.

Reproduce the client measurement with:

```sh
go test ./sdk/mcp -run '^$' -bench BenchmarkMCPCatalogMemory -benchtime=1x -count=1
```

Python/node server RSS is additional and depends on that server. It is intentionally
excluded from the client heap metric; measure each production server separately.

The tool worker's v1 transport and Code server work outputs serialize the full
`tool.Result`, including content. Update worker and agent binaries together. The
default worker payload limit is 1 MiB for business data and model-facing content
combined. Managed Code workers use an 8 MiB limit.

Run the deterministic stdio example with `go run ./sdk/examples/mcp`.
