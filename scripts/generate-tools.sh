#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
toolgen_dir=$(mktemp -d)
trap 'rm -rf "$toolgen_dir"' EXIT HUP INT TERM
go build -o "$toolgen_dir/zenloop-toolgen" ./cmd/zenloop-toolgen
"$toolgen_dir/zenloop-toolgen" "$@" ./...
(cd garden && "$toolgen_dir/zenloop-toolgen" "$@" ./...)
(cd experiments/messaging && "$toolgen_dir/zenloop-toolgen" "$@" ./...)
