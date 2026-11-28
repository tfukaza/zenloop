#!/bin/sh
# Explicitly invoked only when the host is ready for the 72-trial comparison.
set -eu
experiments_dir=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
root=$(dirname -- "$experiments_dir")
bench_dir="$experiments_dir/bench"
if [ "${1:-}" = '--help' ]; then
    echo 'Usage: sh experiments/scripts/bench-comparison.sh [fresh-run-label]'
    echo 'Runs pinned startup/context-ramp/tool-loop comparisons, then inventories installed sizes.'
    exit 0
fi
if [ "$#" -gt 1 ]; then
    echo 'Expected at most one fresh run label.' >&2
    exit 1
fi
label=${1:-comparison-$(date -u +%Y%m%dT%H%M%SZ)}
case "$label" in
    ''|.*|*[!a-zA-Z0-9_-]*) echo 'Run label must contain only letters, digits, _ or - and must not start with a dot.' >&2; exit 1 ;;
esac
cd "$bench_dir"
python="$bench_dir/.venv/bin/python"
out="$bench_dir/results/$label"
if [ -e "$out" ]; then
    echo "Refusing to reuse comparison directory: $out" >&2
    exit 1
fi
"$python" -c 'from arena.footprint import check_pins; check_pins()'
"$python" -c 'from arena.runner import host_snapshot, preflight; raise SystemExit(bool(preflight(host_snapshot())))'
mkdir -p "$bench_dir/results"
mkdir "$out" # A reused label must fail, including previously interrupted runs.
trap 'echo "Interrupted or failed; not a completed comparison. Preserve raw files and use a fresh label." > "$out/RUN_STATUS.md"' 0
mkdir "$out/artifacts"
go -C "$root" build -o "$out/artifacts/zenloop-bench" ./experiments/benchagent
go -C "$root" build -o "$out/artifacts/zlc" ./code/cmd/zlc
{
    echo 'Default Go build settings, no stripping or optional build tags.'
    echo 'go build -o artifacts/zenloop-bench ./experiments/benchagent'
    echo 'go build -o artifacts/zlc ./code/cmd/zlc'
    go version
    go version -m "$out/artifacts/zenloop-bench"
    go version -m "$out/artifacts/zlc"
} > "$out/artifacts/build.txt"
export ZENLOOP_BENCH_BINARY="$out/artifacts/zenloop-bench"
"$python" -m unittest discover -s tests -v > "$out/artifacts/tests.log" 2>&1
"$python" -c 'from arena.runner import host_snapshot, preflight; raise SystemExit(bool(preflight(host_snapshot())))'
"$python" bench.py run --scenario startup,context-ramp,tool-loop \
    --harness zenloop,adk,langgraph,pydantic,vercel,codex,pi,claude \
    --repeats 3 --label "$label" > "$out/artifacts/run.log" 2>&1
"$python" bench.py validate "$out"
"$python" -m arena.footprint --out "$out/sizes" \
    --bench-binary "$out/artifacts/zenloop-bench" --cli-binary "$out/artifacts/zlc"
echo 'Completed. Review validation warnings and host pressure before publication.' > "$out/RUN_STATUS.md"
trap - 0
echo "$out"
