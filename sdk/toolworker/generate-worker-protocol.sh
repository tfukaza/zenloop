#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
# Install protoc 29.3 separately; Go plugins are pinned in a temporary directory.
if ! protoc --version | grep -qx 'libprotoc 29.3'; then
    echo 'protoc 29.3 is required' >&2
    exit 1
fi
worker_tools=$(mktemp -d)
trap 'rm -rf "$worker_tools"' EXIT HUP INT TERM
GOBIN="$worker_tools" go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.11
GOBIN="$worker_tools" go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.1
if [ "${1:-}" = '-check' ]; then
    PATH="$worker_tools:$PATH" protoc -I . --go_out="$worker_tools" --go_opt=module=github.com/tfukaza/zenloop --go-grpc_out="$worker_tools" --go-grpc_opt=module=github.com/tfukaza/zenloop sdk/toolworker/internal/wire/worker.proto
    for file in worker.pb.go worker_grpc.pb.go; do
        cmp "sdk/toolworker/internal/wire/$file" "$worker_tools/sdk/toolworker/internal/wire/$file"
    done
elif [ "$#" = 0 ]; then
    PATH="$worker_tools:$PATH" protoc -I . --go_out=. --go_opt=module=github.com/tfukaza/zenloop --go-grpc_out=. --go-grpc_opt=module=github.com/tfukaza/zenloop sdk/toolworker/internal/wire/worker.proto
else
    echo 'usage: generate-worker-protocol.sh [-check]' >&2
    exit 1
fi
