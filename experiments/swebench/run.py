#!/usr/bin/env python3
"""Prepare, qualify, and run a one-task Zenloop/Pi/Claude Code development pilot."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys
import time
import uuid

import adapters
from audit import AuditRelay
import environment
from fixture_server import FixtureServer, SOURCE, FIXED_SOURCE, TEST, PROMPT
import patches

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NODE_IMAGE = "node:22.22.0-bookworm-slim"
DEFAULT_STATE = ROOT / "bin/swebench/setup"
TASK_PROMPT = """Resolve the following issue in this repository. Inspect the code, make the
necessary implementation changes, add appropriate regression tests, and run
relevant tests. Leave your changes in the working tree and summarize what you
changed and tested. Work from this checkout; do not look up the historical fix.

{problem}
"""


def manifest():
    return json.loads((HERE / "manifest.json").read_text())


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def run_command(args, *, timeout=30, env=None, cwd=None):
    return subprocess.run(args, timeout=timeout, capture_output=True, text=True,
                          check=True, env=env, cwd=cwd)


def prepare(state, task=None):
    setup = environment.prepare(state, task or manifest()["task"], ROOT)
    state = Path(state).resolve()
    setup["status"] = "failed"
    write_json(state / "setup.json", setup)
    try:
        build = state / "build"
        build.mkdir()
        for name in ("Dockerfile", "package.json", "package-lock.json"):
            shutil.copyfile(HERE / name, build / name)
        env = os.environ.copy()
        env.update(CGO_ENABLED="0", GOOS="linux", GOARCH="amd64")
        run_command(["go", "build", "-trimpath", "-tags", "zenloop_anthropic",
                     "-o", str(build / "zlc"), "./code/cmd/zlc"], env=env, cwd=ROOT, timeout=600)
        run_command(["go", "build", "-trimpath", "-o", str(build / "resource-collector"),
                     "./experiments/swebench/resources"], env=env, cwd=ROOT, timeout=600)
        setup["collector_sha256"] = hashlib.sha256((build / "resource-collector").read_bytes()).hexdigest()
        setup["zenloop_sha256"] = hashlib.sha256((build / "zlc").read_bytes()).hexdigest()
        setup["zenloop_build_info"] = run_command(["go", "version", "-m", str(build / "zlc")]).stdout
        setup["zenloop_checkout"] = run_command(["git", "status", "--porcelain"], cwd=ROOT).stdout
        run_command(["docker", "pull", "--platform", "linux/amd64", NODE_IMAGE], timeout=600)
        node = json.loads(run_command(["docker", "image", "inspect", NODE_IMAGE]).stdout)[0]
        setup["node_image_identity"] = node["Id"]
        setup["node_image_digest"] = node["RepoDigests"][0]
        tag = "zenloop-swebench-pilot:" + uuid.uuid4().hex
        args = ["docker", "build", "--platform", "linux/amd64", "--pull=false",
                "--build-arg", "TASK_IMAGE=" + setup["image_digest"],
                "--build-arg", "NODE_IMAGE=" + node["RepoDigests"][0], "--build-arg",
                "BASE_COMMIT=" + setup["task"]["base_commit"], "-t", tag, str(build)]
        with (state / "image-build.log").open("w") as stream:
            subprocess.run(args, stdout=stream, stderr=subprocess.STDOUT, check=True, timeout=1800)
        setup["solver_image"] = json.loads(run_command(["docker", "image", "inspect", tag]).stdout)[0]["Id"]
        setup["versions"] = manifest()["versions"]
        setup["runtime_lock_sha256"] = hashlib.sha256((build / "package-lock.json").read_bytes()).hexdigest()
        setup["host_platform"] = platform.platform()
        setup["status"] = "ready"
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        setup["error"] = str(exc)
        raise
    finally:
        write_json(state / "setup.json", setup)
    return setup


class Solver:
    """Own one disposable container; retain its exact ID for bounded cleanup."""

    def __init__(self, image, output, harness, endpoint, key, *, network=True):
        self.image, self.output, self.harness = image, output, harness
        self.endpoint, self.key, self.ident = endpoint, key, None
        self.network = network

    def __enter__(self):
        output = self.output
        output.mkdir(mode=0o700, parents=True, exist_ok=False)
        home, config, artifacts = output / "home", output / "configuration", output / "artifacts"
        home.mkdir(mode=0o700)
        config.mkdir(mode=0o700)
        artifacts.mkdir(mode=0o700)
        adapters.configure(home, config, self.harness, self.endpoint)
        additions = adapters.environment(self.harness, endpoint=self.endpoint)
        additions.update(PYTHONDONTWRITEBYTECODE="1", PYTHONNOUSERSITE="1",
                         PYTEST_ADDOPTS="-p no:cacheprovider", GIT_CONFIG_GLOBAL="/dev/null",
                         GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_COUNT="1",
                         GIT_CONFIG_KEY_0="safe.directory", GIT_CONFIG_VALUE_0="/testbed")
        args = ["docker", "create", "--pull=never", "--platform", "linux/amd64",
                "--interactive", "--user", f"{os.getuid()}:{os.getgid()}",
                "--cap-drop=ALL", "--security-opt=no-new-privileges",
                "--add-host", "host.docker.internal:host-gateway", "--workdir", "/testbed",
                "--env", "ANTHROPIC_API_KEY"]
        if not self.network:
            args += ["--network=none"]
        for name, value in additions.items():
            args += ["--env", name + "=" + value]
        for source, destination in ((home, "/home/pilot"), (artifacts, "/artifacts")):
            args += ["--mount", f"type=bind,src={source},dst={destination}"]
        if self.harness == "zenloop":
            args += ["--mount", "type=bind,src=" + str(config / ".zenloop/config.yaml") +
                     ",dst=/testbed/.zenloop/config.yaml,readonly"]
        env = environment.child_environment(output)
        env["ANTHROPIC_API_KEY"] = self.key
        try:
            identity = run_command(args + [self.image], env=env).stdout.strip()
            if len(identity) != 64 or any(c not in "0123456789abcdef" for c in identity):
                raise ValueError("Docker did not return a full container ID")
            self.ident = identity
            write_json(output / "container.json", {"id": self.ident, "image": self.image})
            run_command(["docker", "start", self.ident])
            run_command(["docker", "exec", self.ident, "git", "status", "--porcelain"])
            history = run_command(["docker", "exec", self.ident, "git", "rev-list", "--all", "--count"])
            if history.stdout.strip() != "1":
                raise ValueError("solver checkout contains unexpected Git history")
            return self
        except BaseException:
            self.close()
            raise

    def execute(self, prompt, timeout):
        (self.output / "prompt.txt").write_text(prompt)
        started = time.monotonic()
        result = {"status": "error"}
        try:
            with (self.output / "stdout.jsonl").open("w") as stdout, (self.output / "stderr.log").open("w") as stderr:
                process = subprocess.run(["docker", "exec", "--interactive", self.ident,
                                          "/opt/pilot/bin/resource-collector", "--output", "/artifacts",
                                          "--timeout", str(timeout) + "s", "--",
                                          *adapters.command(self.harness, self.endpoint)],
                                         input=prompt, text=True, stdout=stdout, stderr=stderr,
                                         timeout=timeout + 15, env=environment.child_environment(self.output))
            result.update(returncode=process.returncode, status="completed" if process.returncode == 0 else "error")
        except subprocess.TimeoutExpired:
            self.finish_telemetry()
            result.update(status="timeout", error="solver exceeded its execution budget")
        except KeyboardInterrupt:
            self.finish_telemetry()
            result.update(status="interrupted")
            raise
        finally:
            for name in ("resources.json", "resources.jsonl"):
                source = self.output / "artifacts" / name
                if source.exists():
                    shutil.copyfile(source, self.output / name)
            resource_path = self.output / "resources.json"
            if resource_path.exists():
                result["resources"] = json.loads(resource_path.read_text())
                if result["resources"].get("timed_out"):
                    result.update(status="timeout", error="solver exceeded its execution budget")
            else:
                result["resources"] = {"status": "unavailable", "error": "collector did not produce telemetry"}
            result["elapsed_seconds"] = round(time.monotonic() - started, 3)
            write_json(self.output / "execution.json", result)
        return result

    def finish_telemetry(self):
        """Give the wrapper a bounded opportunity to flush after host interruption."""
        pid_file = self.output / "artifacts/collector.pid"
        if not pid_file.exists():
            return
        pid = pid_file.read_text().strip()
        if not pid.isdecimal() or int(pid) <= 1:
            return
        try:
            run_command(["docker", "exec", self.ident, "/bin/kill", "-TERM", pid], timeout=5)
        except (OSError, subprocess.SubprocessError):
            return
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            if (self.output / "artifacts/resources.json").exists():
                return
            time.sleep(0.05)

    def stop(self):
        run_command(["docker", "stop", "--time", "2", self.ident], timeout=15)

    def close(self):
        if self.ident:
            result = {"status": "failed", "id": self.ident}
            try:
                removed = run_command(["docker", "rm", "--force", self.ident], timeout=30)
                result.update(status="passed", stdout=removed.stdout.strip())
                self.ident = None
            finally:
                write_json(self.output / "cleanup.json", result)

    def __exit__(self, *_args):
        self.close()


def adapter_qualification(setup, output, harnesses=adapters.HARNESSES):
    results = []
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    for harness in harnesses:
        row = {"harness": harness, "status": "failed"}
        try:
            with FixtureServer(harness, bind="0.0.0.0") as fixture:
                endpoint = "http://host.docker.internal:" + str(fixture.port)
                with Solver(setup["solver_image"], output / harness, harness, endpoint, fixture.key) as solver:
                    run_command(["docker", "exec", solver.ident, "python3", "-c",
                                 "from pathlib import Path;Path('demo.py').write_text(" + repr(SOURCE) +
                                 ");Path('test_demo.py').write_text(" + repr(TEST) + ")"])
                    execution = solver.execute(PROMPT, 120)
                    solver.stop()
                    after = patches.capture(solver.ident)
                    fixture.assert_complete()
                    if execution["status"] != "completed" or after.get("demo.py", (None, None))[1] != FIXED_SOURCE.encode():
                        raise ValueError("native CLI did not complete the read/edit/test fixture")
                    if execution.get("resources", {}).get("status") != "passed":
                        raise ValueError("essential harness/container RAM and CPU telemetry is unavailable")
                    metrics = adapters.extract(harness, (output / harness / "stdout.jsonl").read_text())
                    if not metrics["success"]:
                        raise ValueError("native CLI did not report successful completion")
                    row.update(status="passed", requests=len(fixture.requests), metrics=metrics,
                               resources=execution["resources"])
        except (OSError, ValueError, subprocess.SubprocessError, AssertionError) as exc:
            row["error"] = str(exc)
        results.append(row)
    result = {"status": "passed" if all(r["status"] == "passed" for r in results) else "failed", "harnesses": results}
    write_json(output / "qualification.json", result)
    return result


def qualify(state, output, harnesses=adapters.HARNESSES):
    setup = environment.load_setup(state)
    if not setup.get("solver_image"):
        raise ValueError("solver image preparation is incomplete")
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    result = {"status": "failed", "solver_image": setup["solver_image"], "harnesses": list(harnesses)}
    try:
        result["versions"] = preflight_versions(setup["solver_image"], output, harnesses)
        result["environment"] = environment.qualify_environment(state, output / "environment")
        if result["environment"]["status"] != "passed":
            raise ValueError("historical baseline/reference qualification failed")
        result["adapters"] = adapter_qualification(setup, output / "adapters", harnesses)
        if result["adapters"]["status"] != "passed":
            raise ValueError("one or more native CLI fixtures failed")
        result["status"] = "passed"
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        result["error"] = str(exc)
    write_json(output / "qualification.json", result)
    return result


def preflight_versions(image, output, harnesses=adapters.HARNESSES):
    """Exercise the actual image binaries before paying for any generation."""
    checks = {"zenloop": ("/opt/pilot/bin/zlc", "providers"),
              "pi": ("/opt/pilot/bin/pi", "--version"),
              "claude": ("/opt/pilot/bin/claude", "--version")}
    versions = {}
    for harness in harnesses:
        argv = checks[harness]
        with Solver(image, output / ("version-" + harness), harness,
                    "http://127.0.0.1:1", "synthetic-version-check", network=False) as solver:
            result = subprocess.run(["docker", "exec", solver.ident, *argv], timeout=60,
                                    capture_output=True, text=True, errors="replace",
                                    env=environment.child_environment(output))
            (solver.output / "stdout.log").write_text(result.stdout)
            (solver.output / "stderr.log").write_text(result.stderr)
        text = result.stdout.strip()
        expected = manifest()["versions"].get(harness, "anthropic")
        passed = result.returncode == 0 and expected in text
        versions[harness] = {"status": "passed" if passed else "failed", "text": text,
                             "returncode": result.returncode}
        write_json(output / "versions.json", versions)
        if not passed:
            raise ValueError(harness + " version check failed; inspect version-" + harness + "/stderr.log")
    return versions


def tool_failures(harness, artifacts):
    """Extract command outcomes from retained native transcripts, not CLI exit status."""
    if harness != "zenloop":
        return {"status": "unavailable", "reason": "native transcript parser not implemented"}
    calls, failures = {}, []
    paths = sorted(Path(artifacts).glob("transcripts/*/*.jsonl"))
    if not paths:
        return {"status": "unavailable", "reason": "no retained transcript"}
    try:
        for path in paths:
            for line in path.read_text().splitlines():
                message = json.loads(line).get("message", {}).get("Message", {})
                for call in message.get("tool_calls", []):
                    calls[call["id"]] = call
                for result in message.get("tool_results", []):
                    data = result.get("data") or {}
                    code = data.get("exit_code")
                    if not isinstance(code, int) or code == 0:
                        continue
                    call = calls.get(result["call_id"], {})
                    failures.append({"call_id": result["call_id"], "exit_code": code,
                                     "command": call.get("arguments", {}).get("command", "unavailable"),
                                     "diagnostic": (data.get("stderr") or data.get("stdout") or "")[-1500:]})
    except (OSError, ValueError, TypeError, AttributeError, KeyError):
        return {"status": "unavailable", "reason": "retained transcript could not be parsed"}
    return {"status": "available", "count": len(failures), "commands": failures}


def attempt(state, setup, output, harness, prompt):
    row = {"harness": harness, "execution": {"status": "error"}, "qualified": False,
           "grade": {"status": "not_run"}}
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    patch = ""
    try:
        with AuditRelay(output / "requests.jsonl") as audit:
            with Solver(setup["solver_image"], output / "solver", harness, audit.endpoint,
                        os.environ["ANTHROPIC_API_KEY"]) as solver:
                before = patches.capture(solver.ident)
                row["execution"] = solver.execute(prompt, manifest()["timeout_seconds"])
                solver.stop()
                after = patches.capture(solver.ident)
                patch = patches.create_patch(before, after)
                (output / "patch.diff").write_text(patch)
                prediction = {"instance_id": setup["task"]["instance_id"],
                              "model_name_or_path": harness + "-" + adapters.MODEL,
                              "model_patch": patch}
                (output / "predictions.jsonl").write_text(json.dumps(prediction) + "\n")
                row["tool_failures"] = tool_failures(harness, output / "solver/artifacts")
                row["metrics"] = adapters.extract(harness, (output / "solver/stdout.jsonl").read_text())
                if row["execution"]["status"] == "completed" and not row["metrics"]["success"]:
                    row["execution"].update(status="error", error="native CLI did not report successful completion")
        row["audit"] = audit.summary()
        row["qualified"] = row["audit"]["qualified"]
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        row["error"] = str(exc)
    except KeyboardInterrupt:
        row["execution"]["status"] = "interrupted"
        write_json(output / "result.json", row)
        raise
    if (output / "patch.diff").exists():
        try:
            row["grade"] = environment.evaluate(state, patch, output / "evaluation", harness)
        except (OSError, ValueError, subprocess.SubprocessError) as exc:
            row["grade"] = {"status": "error", "error": str(exc)}
    if (output / "patch.diff").exists():
        try:
            if setup["task"]["instance_id"] in environment.CANDIDATE_COMMANDS:
                row["candidate_validation"] = environment.validate_candidate(
                    state, patch, output / "candidate-validation")
            else:
                row["candidate_validation"] = {"status": "unavailable"}
        except (OSError, ValueError, subprocess.SubprocessError) as exc:
            row["candidate_validation"] = {"status": "error", "error": str(exc)}
    write_json(output / "result.json", row)
    return row


def resource_tables(run):
    lines = ["", "Resource metrics cover CLI execution only; 100% CPU means one occupied core.",
             "Harness RSS/CPU are sampled; container includes tools and collector overhead."]
    for scope in ("harness", "container"):
        lines += ["", "| " + scope.title() + " | Average RAM MiB | Sampled peak RAM MiB | CPU seconds | Average CPU % | Read MiB | Write MiB |",
                  "|---|---:|---:|---:|---:|---:|---:|"]
        for row in run["attempts"]:
            stats = row.get("execution", {}).get("resources", {}).get(scope, {})
            def number(key, divisor=1):
                value = stats.get(key)
                return "N/A" if value is None else f"{value / divisor:.3f}"
            cpu = "cpu_total_seconds" if scope == "harness" else "cpu_usage_seconds"
            keys = [("average_memory_bytes", 1048576), ("sampled_peak_memory_bytes", 1048576),
                    (cpu, 1), ("average_cpu_percent", 1), ("io_read_bytes", 1048576), ("io_write_bytes", 1048576)]
            lines.append("| " + row["harness"] + " | " + " | ".join(number(k, d) for k, d in keys) + " |")
    lines += ["", "| Container network | Receive MiB | Transmit MiB |", "|---|---:|---:|"]
    for row in run["attempts"]:
        stats = row.get("execution", {}).get("resources", {}).get("container", {})
        values = ["N/A" if stats.get(k) is None else f"{stats[k] / 1048576:.3f}" for k in ("network_rx_bytes", "network_tx_bytes")]
        lines.append("| " + row["harness"] + " | " + " | ".join(values) + " |")
    lines += ["", "Raw telemetry is in each solver/resources.jsonl and resources.json.",
              "Process storage I/O includes waited-for children; character I/O includes pipes. Do not sum these counters.",
              "Container memory is cgroup usage including cache, not RSS; kernel lifetime peak includes setup.",
              "Unavailable counters are N/A. Container network includes all interfaces and is not per-process attribution."]
    return lines


def report_markdown(run):
    lines = ["# SWE-bench development pilot", "", "One attempt per selected harness; no automatic retries.",
             "Native prompts and tools differ. AMD64 execution on the recorded host; not a representative benchmark score.",
             "", "| Harness | Execution | Model/settings verified | Grade | Seconds | Model calls | Tool calls |",
             "|---|---|---|---|---:|---:|---:|"]
    for row in run["attempts"]:
        metrics = row.get("metrics", {})
        lines.append("| {harness} | {execution} | {qualified} | {grade} | {seconds} | {calls} | {tools} |".format(
            harness=row["harness"], execution=row["execution"]["status"], qualified=row["qualified"],
            grade=row["grade"]["status"], seconds=row["execution"].get("elapsed_seconds", "N/A"),
            calls=metrics.get("model_calls", "N/A"), tools=metrics.get("tool_calls", "N/A")))
    lines.extend(["", "| Harness | Complete candidate test validation |",
                  "|---|---|"])
    for row in run["attempts"]:
        lines.append("| " + row["harness"] + " | " +
                     row.get("candidate_validation", {}).get("status", "unavailable") + " |")
    lines.extend(["", "| Harness | Uncached input tokens | Cache write tokens | Cache read tokens | Output tokens |",
                  "|---|---:|---:|---:|---:|"])
    for row in run["attempts"]:
        usage = row.get("audit", {}).get("usage", [])

        def total(field):
            if not usage or any(not isinstance(item, dict) or not isinstance(item.get(field), int) for item in usage):
                return "N/A"
            return str(sum(item[field] for item in usage))

        fields = ("input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens", "output_tokens")
        lines.append("| " + row["harness"] + " | " + " | ".join(total(field) for field in fields) + " |")
    lines.extend(["", "## Nonzero tool commands", "",
                  "Command failures are model feedback; they do not by themselves indicate a harness crash.", ""])
    for row in run["attempts"]:
        failures = row.get("tool_failures", {})
        lines.append("- " + row["harness"] + ": " + str(failures.get("count", "unavailable")))
        for command in failures.get("commands", []):
            lines.extend(["", "Command (exit " + str(command["exit_code"]) + "):", "",
                          "```text", command["command"].replace("```", "~~~"), "```", "",
                          "```text", command["diagnostic"].replace("```", "~~~"), "```"])
    lines.extend(["", "Per-request provider token and cache usage is retained in requests.jsonl and each result.json.",
                  "A resolved grading result with unverified model/settings is not a qualified comparison."])
    lines.extend(resource_tables(run))
    return "\n".join(lines) + "\n"


def compare(state, qualification, output, harnesses):
    if os.environ.get("ZENLOOP_LIVE_TESTS") != "1":
        raise ValueError("set ZENLOOP_LIVE_TESTS=1 to enable paid model calls")
    if not os.environ.get("ANTHROPIC_API_KEY", "").strip():
        raise ValueError("supply ANTHROPIC_API_KEY through the environment")
    setup = environment.load_setup(state)
    proof = json.loads(qualification.read_text())
    validate_qualification(proof, setup, harnesses)
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    prompt = TASK_PROMPT.format(problem=(Path(setup["task_dir"]) / "problem_statement.md").read_text().strip())
    run = {"kind": "development-pilot", "task": setup["task"], "model": adapters.MODEL,
           "solver_image": setup["solver_image"], "zenloop_sha256": setup["zenloop_sha256"],
           "qualification": str(qualification.resolve()), "host_platform": platform.platform(),
           "attempts": [], "status": "interrupted"}
    write_json(output / "run.json", run)
    try:
        for harness in harnesses:
            row = attempt(state, setup, output / harness, harness, prompt)
            run["attempts"].append(row)
            write_json(output / "run.json", run)
        run["status"] = "completed"
        (output / "REPORT.md").write_text(report_markdown(run))
    except BaseException as exc:
        run["error"] = str(exc) or type(exc).__name__
        run["status"] = "failed" if not isinstance(exc, KeyboardInterrupt) else "interrupted"
        raise
    finally:
        write_json(output / "run.json", run)
    return run


def validate_qualification(proof, setup, selected):
    """Authorize only harnesses that completed both environment and CLI checks."""
    names = proof.get("harnesses")
    if (proof.get("status") != "passed" or proof.get("solver_image") != setup.get("solver_image")
            or not isinstance(names, list) or not names or len(set(names)) != len(names)
            or not set(names) <= set(adapters.HARNESSES) or not set(selected) <= set(names)):
        raise ValueError("matching baseline/reference and selected-harness qualification is required")
    versions = proof.get("versions", {})
    checked = proof.get("adapters", {})
    entries = checked.get("harnesses", [])
    evidence = {entry.get("harness"): entry.get("status") for entry in entries}
    historical = proof.get("environment", {})
    if (set(versions) != set(names) or len(entries) != len(names) or set(evidence) != set(names)
            or checked.get("status") != "passed" or any(evidence[name] != "passed" for name in names)
            or any(versions[name].get("status") != "passed" for name in names)
            or any(entry.get("resources", {}).get("status") != "passed" for entry in entries)
            or historical.get("status") != "passed"
            or historical.get("image_identity") != setup.get("image_identity")
            or historical.get("baseline", {}).get("status") != "baseline_verified"
            or historical.get("reference", {}).get("status") != "resolved"):
        raise ValueError("qualification evidence is incomplete for the selected harnesses")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("prepare", "qualify", "compare"))
    parser.add_argument("--state", type=Path, default=DEFAULT_STATE)
    parser.add_argument("--output", type=Path)
    parser.add_argument("--qualification", type=Path)
    parser.add_argument("--harness", choices=adapters.HARNESSES, action="append")
    parser.add_argument("--task", choices=tuple(environment.TASKS),
                        help="pinned task to prepare; defaults to the original Flask pilot")
    args = parser.parse_args()
    if args.task and args.action != "prepare":
        parser.error("--task is only used during prepare; other actions use the frozen state")
    try:
        if args.action == "prepare":
            result = prepare(args.state, environment.TASKS[args.task] if args.task else None)
        elif args.action == "qualify":
            if args.output is None:
                parser.error("qualify requires a new --output directory")
            result = qualify(args.state, args.output.resolve(), tuple(dict.fromkeys(args.harness or adapters.HARNESSES)))
        else:
            if args.output is None or args.qualification is None:
                parser.error("compare requires --output and --qualification")
            result = compare(args.state, args.qualification, args.output.resolve(),
                             tuple(dict.fromkeys(args.harness or adapters.HARNESSES)))
        print(json.dumps(result, indent=2))
        return 0 if result.get("status") in ("ready", "passed", "completed") else 1
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        print(str(exc), file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
