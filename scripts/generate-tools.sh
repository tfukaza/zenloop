#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
toolgen_dir=$(mktemp -d)
trap 'rm -rf "$toolgen_dir"' EXIT HUP INT TERM
go build -o "$toolgen_dir/zenloop-toolgen" ./sdk/cmd/zenloop-toolgen
(cd sdk && "$toolgen_dir/zenloop-toolgen" "$@" ./...)
"$toolgen_dir/zenloop-toolgen" "$@" ./...
