#!/bin/sh
# Build the native benchmark adapter before the arena starts measuring it.
set -eu
experiments_dir=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
root=$(dirname -- "$experiments_dir")
bench_dir="$experiments_dir/bench"
python="$bench_dir/.venv/bin/python"
if [ ! -x "$python" ]; then
    echo 'Benchmark environment missing: follow experiments/bench/README.md Setup first.' >&2
    exit 1
fi
mkdir -p "$root/bin"
cd "$root"
go build -o "$root/bin/zenloop-bench" ./experiments/benchagent
export ZENLOOP_BENCH_BINARY="$root/bin/zenloop-bench"
exec "$python" "$bench_dir/bench.py" "$@"
