#!/bin/sh
# Build the native benchmark adapter before the arena starts measuring it.
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
python="$root/bench/.venv/bin/python"
if [ ! -x "$python" ]; then
    echo 'Benchmark environment missing: follow bench/README.md Setup first.' >&2
    exit 1
fi
mkdir -p "$root/bin"
cd "$root"
go build -o "$root/bin/zenloop-bench" ./internal/benchagent
export ZENLOOP_BENCH_BINARY="$root/bin/zenloop-bench"
exec "$python" "$root/bench/bench.py" "$@"
