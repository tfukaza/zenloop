#!/usr/bin/env python3
"""Run the local keychain deployment demo using an existing Zenloop CLI binary."""

import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import platform
import re
import shutil
import subprocess
import sys
import time

ROOT = Path(__file__).resolve().parents[3]
FIXTURE = ROOT / "code/examples/deployment/repository"
REQUIRED = {"README.md", "stock.go", "stock_test.go"}
TOOLS = {"read", "glob", "search"}
PROMPT = """Inspect this Stock repository using the available read tools.
Read all of README.md, stock.go, and stock_test.go. Write a short Markdown report
explaining its purpose, implementation, and test coverage, citing those paths.
Include the computed results in the form Available(7, 2) = N and
Available(2, 5) = N. Do not execute code or modify files. Return the report as
your final answer; the caller will save it. Stay within this repository.
"""


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def prepare(output, model, *, source="keychain", base_url=None):
    """Create a fresh run directory. Environment/URL overrides are for tests only."""
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    workspace = output / "workspace"
    shutil.copytree(FIXTURE, workspace)
    (workspace / "go.mod.fixture").rename(workspace / "go.mod")
    (workspace / ".zenloop").mkdir()
    credentials = {"source": source}
    if source == "env":
        credentials["variable"] = "ZENLOOP_DEMO_TEST_KEY"
    config = {
        "name": "repository-reviewer",
        "clients": {"anthropic": {"provider": "anthropic", "connection": {"credential": credentials}}},
        "model": {"client": "anthropic", "id": model, "max_output_tokens": 1200},
        "tools": sorted(TOOLS), "skills": [], "subagents": [],
        "compaction": {"enabled": False},
        "limits": {"max_model_calls": 6, "model_timeout": "45s", "tool_timeout": "10s"},
    }
    if base_url:
        config["clients"]["anthropic"]["base_url"] = base_url
    # JSON is a YAML subset: this avoids a Python YAML dependency.
    clients = config.pop("clients")
    write_json(workspace / ".zenloop/config.yaml", {"session": {"clients": clients}, "defaults": config})
    (output / "prompt.txt").write_text(PROMPT, encoding="utf-8")
    return workspace


def command(binary, output):
    return [str(binary), "--cwd", str(output / "workspace"),
            "--transcript-dir", str(output / "transcripts"), "--json", "--verbose"]


def snapshot(directory):
    files = {}
    for path in directory.rglob("*"):
        if path.is_symlink():
            raise ValueError("unexpected symlink in repository")
        if path.is_file() and path.relative_to(directory).as_posix() != ".zenloop/config.yaml":
            files[path.relative_to(directory).as_posix()] = path.read_bytes()
    return files


def fixture_path(workspace, value, container_workspace=None):
    if not isinstance(value, str):
        raise ValueError("read path is missing")
    if container_workspace is not None:
        path = PurePosixPath(value)
        if ".." in path.parts:
            raise ValueError("read escaped the demo repository")
        if path.is_absolute():
            try:
                value = path.relative_to(container_workspace).as_posix()
            except ValueError as exc:
                raise ValueError("read escaped the demo repository") from exc
    try:
        return (workspace / value).resolve().relative_to(workspace.resolve()).as_posix()
    except ValueError as exc:
        raise ValueError("read escaped the demo repository") from exc


def fixture_snapshot():
    originals = snapshot(FIXTURE)
    originals["go.mod"] = originals.pop("go.mod.fixture")
    return originals


def validate(output, *, container_workspace=None, extra_tools=frozenset()):
    """Validate real CLI evidence against the original fixture, not model claims."""
    workspace = output / "workspace"
    originals = fixture_snapshot()
    if snapshot(workspace) != originals:
        raise ValueError("repository file set or contents changed")
    result = json.loads((output / "result.json").read_text())
    if (result.get("error") or result.get("stop_reason") != "complete"
            or result.get("model_calls", 0) < 2 or result.get("tool_calls", 0) < 3):
        raise ValueError("CLI did not report successful model and tool rounds")
    report = result.get("text", "")
    if not isinstance(report, str) or not all(path in report for path in REQUIRED):
        raise ValueError("report is missing file references")
    for expression in (r"Available\(\s*7\s*,\s*2\s*\)\s*=\s*5\b",
                       r"Available\(\s*2\s*,\s*5\s*\)\s*=\s*0\b"):
        if not re.search(expression, report):
            raise ValueError("report is missing a correct inventory calculation")

    logs = list((output / "transcripts").glob("*/*.jsonl"))
    if len(logs) != 1:
        raise ValueError("expected exactly one agent transcript")
    calls, results, coverage = {}, {}, {}
    final_text = None
    errors = 0
    for line in logs[0].read_text().splitlines():
        record = json.loads(line)
        if record.get("version") != 1:
            raise ValueError("unsupported transcript version")
        message = record.get("message", {}).get("Message", {})
        if message.get("role") == "assistant":
            final_text = message.get("text", "")
        for call in message.get("tool_calls", []):
            ident = call.get("id")
            if not ident or ident in calls or call.get("name") not in TOOLS | extra_tools:
                raise ValueError("duplicate, missing, or unexpected tool call")
            calls[ident] = call
        for item in message.get("tool_results", []):
            ident = item.get("call_id")
            call = calls.get(ident)
            if call is None or ident in results or item.get("name") != call["name"]:
                raise ValueError("unmatched or duplicate tool result")
            results[ident] = item
            if item.get("error"):
                errors += 1
                continue
            if call["name"] != "read":
                continue
            args, data = call["arguments"], item["data"]
            path = fixture_path(workspace, args.get("path"), container_workspace)
            if path not in originals or fixture_path(workspace, data.get("path"), container_workspace) != path:
                raise ValueError("read result has an unexpected path")
            lines = originals[path].decode().splitlines()
            start, end = data.get("start_line"), data.get("end_line")
            if (not isinstance(start, int) or not isinstance(end, int)
                    or start != args.get("start_line", 1) or not start <= end <= len(lines)
                    or end > args.get("end_line", len(lines))):
                raise ValueError("read result has an invalid range")
            expected = "".join(f"{n}: {lines[n-1]}\n" for n in range(start, end + 1))
            if data.get("text") != expected:
                raise ValueError("read tool returned incorrect file contents")
            coverage.setdefault(path, set()).update(range(start, end + 1))
    if not calls or calls.keys() != results.keys() or len(calls) != result["tool_calls"]:
        raise ValueError("tool-call accounting does not match transcript")
    if final_text != report:
        raise ValueError("final transcript text differs from CLI report")
    for path in REQUIRED:
        if coverage.get(path) != set(range(1, len(originals[path].decode().splitlines()) + 1)):
            raise ValueError(f"missing complete read evidence for {path}")
    return {"status": "passed", "read_files": sorted(coverage), "tool_errors": errors,
            "model_calls": result["model_calls"], "tool_calls": result["tool_calls"],
            "checks": ["fixture unchanged", "read tool results verified", "complete file reads",
                       "report references and calculations", "final transcript agreement"]}


def run_demo(binary, model, output, timeout):
    """Run the signed/authorized executable without rebuilding or changing keys."""
    binary, output = binary.resolve(), output.resolve()
    if not binary.is_file() or not os.access(binary, os.X_OK):
        raise ValueError("--zlc must name an existing executable")
    if not model.strip() or timeout <= 0:
        raise ValueError("an explicit model and positive timeout are required")
    workspace = prepare(output, model)
    started = time.monotonic()
    digest = hashlib.sha256()
    with binary.open("rb") as executable:
        for block in iter(lambda: executable.read(65536), b""):
            digest.update(block)
    metadata = {"mode": "live-keychain", "provider": "anthropic", "model": model,
                "credential_source": "keychain", "platform": platform.platform(),
                "cli_sha256": digest.hexdigest()}
    write_json(output / "run.json", metadata)
    validation = {"status": "failed"}
    try:
        with (output / "auth-status.json").open("w") as stdout, (output / "auth-stderr.log").open("w") as stderr:
            status = subprocess.run([str(binary), "auth", "status", "--json", "--cwd", str(workspace)],
                                    stdout=stdout, stderr=stderr, timeout=min(timeout, 15), check=False)
        if status.returncode:
            raise ValueError("credential status failed; inspect auth-stderr.log")
        entries = json.loads((output / "auth-status.json").read_text())
        if not any(entry.get("provider") == "anthropic" and entry.get("source") == "keychain"
                   and entry.get("state") == "present" for entry in entries):
            raise ValueError("Anthropic keychain entry is not present; see auth-status.json")
        with (output / "result.json").open("w") as stdout, (output / "stderr.log").open("w") as stderr:
            process = subprocess.run(command(binary, output), input=PROMPT, text=True,
                                     stdout=stdout, stderr=stderr,
                                     timeout=max(0.001, timeout - (time.monotonic() - started)), check=False)
        if process.returncode:
            raise ValueError("Zenloop failed; inspect result.json and stderr.log")
        validation = validate(output)
        (output / "report.md").write_text(json.loads((output / "result.json").read_text())["text"] + "\n")
        return validation
    except (OSError, ValueError, subprocess.TimeoutExpired) as exc:
        validation = {"status": "failed", "error": str(exc)}
        raise ValueError(str(exc)) from exc
    finally:
        validation["elapsed_seconds"] = round(time.monotonic() - started, 3)
        write_json(output / "validation.json", validation)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--zlc", type=Path, required=True)
    parser.add_argument("--model", required=True)
    parser.add_argument("--output", type=Path, required=True, help="new private artifact directory")
    parser.add_argument("--timeout", type=float, default=180)
    args = parser.parse_args()
    if os.environ.get("ZENLOOP_LIVE_TESTS") != "1":
        parser.error("set ZENLOOP_LIVE_TESTS=1 to enable this paid keychain demo")
    try:
        result = run_demo(args.zlc, args.model, args.output, args.timeout)
    except (OSError, ValueError) as exc:
        print(str(exc), file=sys.stderr)
        return 1
    print(json.dumps(result, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
