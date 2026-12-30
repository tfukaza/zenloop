#!/usr/bin/env python3
"""Permanent, local-only resource workloads; no credentials or paid inference.

Messaging workloads credit Kaleado/nqueue and Kaleado/nchat as inspiration.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys
import tempfile
import time
from types import SimpleNamespace

import psutil

from integrated_measure import Monitor, Process, fixture_get, validate_deliveries, wait_deliveries
from queue_measure import RESP, info, sha256, trial as queue_trial, verify_config
from resources_report import counter_delta, markdown, process_delta, publication_ledger, summarize, validate_trial, validate_workload

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
PROVIDERS = ("openai", "anthropic", "google", "inception")
MODES = ("disabled", "embedded", "remote")


class ResourceMonitor(Monitor):
    """Use the shared sampler while making reused PID failures explicit."""
    def __init__(self, capture_io=False):
        self.capture_io = capture_io
        self.os_checkpoints = {}
        super().__init__()

    def begin(self, name):
        super().begin(name)
        if self.capture_io:
            self.os_checkpoints[name] = {role: process_snapshot({"pid": pid, "created": self.created[pid]})
                                         for pid, role in self.roles.items()}

    def sample_locked(self):
        current = super().sample_locked()
        for pid in self.roles:
            if str(pid) in current:
                continue
            try:
                if psutil.Process(pid).create_time() != self.created[pid]:
                    raise RuntimeError(f"PID {pid} reused during sampling")
            except psutil.NoSuchProcess:
                pass
        return current


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2, allow_nan=False) + "\n")


def case(name, scenario, provider="fake", mode="disabled", agents=1, active=0, rounds=0, **extra):
    value = dict(name=name, scenario=scenario, provider=provider, mode=mode, agents=agents, active=active,
                 rounds=rounds, tool_bytes=4096, replay_bytes=0 if provider == "fake" else 1024,
                 idle_seconds=12 if scenario == "idle" else 0)
    value.update(extra)
    return value


def cases(suite):
    if suite == "quick":
        return [case("empty", "idle", agents=0, idle_seconds=.02),
                case("core-one", "history", active=1, rounds=3),
                *[case(f"{p}-quick", "history", p, active=1, rounds=3) for p in PROVIDERS],
                case("targeted-quick", "targeted", "openai", "embedded", agents=4)]
    result = [case("empty", "idle", agents=0)]
    result += [case(f"idle-{agents}-{mode}", "idle", mode=mode, agents=agents)
               for agents in [1, 8, 32] for mode in MODES]
    result += [case(f"core-{active}", "history", agents=active, active=active, rounds=50) for active in [1, 4]]
    result += [case(f"history-{provider}-{active}-{mode}", "history", provider, mode,
                    agents=active, active=active, rounds=50)
               for provider in PROVIDERS for active in [1, 4] for mode in MODES]
    for provider in ["fake", "openai"]:
        growth = case(f"growth-{provider}", "growth", provider, active=1, rounds=256, checkpoints=[16, 64, 256])
        growth["tool_bytes"] = 65536
        result.append(growth)
    result.append(case("growth-fake-compaction", "growth", "fake", active=1, rounds=256, checkpoints=[16,64,256], tool_bytes=65536, compaction=True))
    for mode in ["embedded", "remote"]:
        result += [case(f"burst-{mode}", "burst", "openai", mode, agents=8, active=4, rounds=50),
                   case(f"fanout-{mode}", "fanout", "openai", mode, agents=32),
                   case(f"targeted-{mode}", "targeted", "openai", mode, agents=32)]
    result += [case("transcripts", "history", "openai", active=1, rounds=50, transcripts=True),
               case("file-read", "history", "openai", active=1, rounds=50, file_tool=True)]
    result += [case(f"queue-{mode}-{shape}-{size}", "queue", mode=mode, shape=shape, body_bytes=size)
               for mode in ["embedded", "remote", "bare"] for shape in ["direct", "fanout"]
               for size in [1024, 16384] if mode != "bare" or shape == "direct"]
    return result


def schedule(planned, repeats, compare=False, diagnostics=False):
    result = []
    for repeat in range(repeats):
        for workload in planned:
            variants = ["baseline", "candidate"] if compare else ["candidate"]
            if repeat % 2:
                variants.reverse()
            for variant in variants:
                result.append(dict(case=workload, repeat=repeat, variant=variant, diagnostics=False))
                if diagnostics and workload["scenario"] != "queue":
                    result.append(dict(case=workload, repeat=repeat, variant=variant, diagnostics=True))
    return result


def compare_manifests(baseline, candidate):
    for field in ["schema_version", "cases", "go", "go_env", "platform", "architecture", "runtime_environment", "valkey", "valkey_sha256", "python", "psutil", "logical_cpus", "harness"]:
        if baseline.get(field) != candidate.get(field):
            raise ValueError(f"incompatible baseline {field}")
    if not set(candidate["artifacts"]).issubset(baseline["artifacts"]):
        raise ValueError("baseline lacks required artifacts")
    for name, artifact in baseline["artifacts"].items():
        path = Path(baseline["directory"]) / artifact["file"]
        if name in candidate["artifacts"]:
            def compiler_settings(value):
                return {key: setting for key, setting in value.get("build_settings", {}).items()
                        if not key.startswith("vcs.")}
            if compiler_settings(artifact) != compiler_settings(candidate["artifacts"][name]):
                raise ValueError(f"incompatible {name} compiler settings")
        if not path.is_file() or sha256(path) != artifact["sha256"]:
            raise ValueError(f"baseline artifact changed: {name}")


def process_snapshot(identity):
    process = psutil.Process(identity["pid"])
    if process.create_time() != identity["created"]:
        raise RuntimeError("PID reused during resource measurement")
    cpu = process.cpu_times()
    try:
        io = process.io_counters()._asdict()
    except (AttributeError, NotImplementedError, psutil.AccessDenied):
        io = None
    return {**identity, "rss_bytes": process.memory_info().rss, "cpu_seconds": cpu.user + cpu.system,
            "io": io, "threads": process.num_threads(), "fds": process.num_fds()}


def valkey_delta(before, after):
    fields = ["total_commands_processed", "total_net_input_bytes", "total_net_output_bytes",
              "aof_rewrites", "total_connections_received"]
    result = {}
    for field in fields:
        first, last = before.get(field), after.get(field)
        result[field] = counter_delta(int(first) if first is not None else None,
                                      int(last) if last is not None else None, field)
    result["aof_current_size_bytes"] = {"before": int(before["aof_current_size"]) if "aof_current_size" in before else None,
                                        "after": int(after["aof_current_size"]) if "aof_current_size" in after else None}
    commands = {}
    for key in before.keys() | after.keys():
        if key.startswith("cmdstat_"):
            def calls(values):
                fields = dict(pair.split("=", 1) for pair in values.get(key, "calls=0").split(","))
                return int(fields["calls"])
            commands[key.removeprefix("cmdstat_")] = counter_delta(calls(before), calls(after), key)
    result["command_calls"] = commands
    result["observer_info_requests"] = 1
    result["command_note"] = "Includes internal Lua commands; not network roundtrips. INFO observer traffic is included."
    return result


def run_trial(args, item, index, artifacts):
    directory = args.output / f"trial-{index:04d}"
    directory.mkdir()
    workload = item["case"]
    if workload["scenario"] == "queue":
        return run_queue(args, item, directory, artifacts)
    row = {**item, "valid": False, "pids": {}, "phases": {}, "checkpoints": {}}
    processes, connections = [], []
    monitor = ResourceMonitor()
    worker = fixture = proxy = None
    url = None
    admin = None
    publications, models_by_queue = [], {}

    def add(process, role, pid=None):
        if process is not None:
            processes.append(process)
        pid = pid or process.pid
        identity = {"pid": pid, "created": psutil.Process(pid).create_time()}
        row["pids"][role] = identity
        if role != "controller":
            monitor.add(pid, role)
        return identity

    def checkpoint(name, reply=None):
        value = {"worker": reply if reply is not None else worker.call(kind="stats"),
                 "processes": {role: process_snapshot(identity) for role, identity in row["pids"].items()},
                 "monotonic_seconds": time.monotonic()}
        if proxy:
            value["proxy"] = proxy.call(kind="stats")["stats"]
        row["checkpoints"][name] = value
        if item["diagnostics"]:
            worker.call(kind="checkpoint", name=name)
        return value

    def begin(name):
        monitor.begin(name)
        if proxy:
            proxy.call(kind="phase", name=name)

    def start(rounds):
        native = workload["provider"] != "fake"
        worker.call(kind="start", active=workload["active"], rounds=rounds, block=True, block_request=native)
        if native:
            worker.call(kind="wait-request-blocked")
            checkpoint(f"request-{rounds}")
            worker.call(kind="release-request")
        worker.call(kind="wait-blocked")
        checkpoint(f"tool-{rounds}")

    def publish(**kwargs):
        reply = worker.call(kind="publish", **kwargs)
        publications.extend(reply["publications"])

    with tempfile.TemporaryDirectory(prefix="zr-", dir="/tmp") as temporary:
        base = Path(temporary)
        try:
            add(None, "controller", os.getpid())
            if workload["provider"] != "fake":
                fixture = Process([str(artifacts["worker"]), "-role", "fixture"], directory / "fixture.stderr")
                add(fixture, "fixture")
                url = fixture.receive()["url"]
            broker = base / "broker.sock"
            if workload["mode"] == "remote":
                service = Process([str(artifacts["service"]), "-socket", str(broker), "-data", str(base / "data"),
                                   "-valkey", str(args.valkey)], directory / "broker.stderr")
                add(service, "service")
                if not service.line().startswith("zlc-broker ready:"):
                    raise RuntimeError("Broker did not become ready")
                admin = RESP(base / "data" / "v.sock")
                connections.append(admin)
                row["verified_valkey_config"] = verify_config(admin)
                first_info = info(admin)
                add(None, "valkey", int(first_info["process_id"]))
                if item["diagnostics"]:
                    incoming = base / "proxy.sock"
                    proxy = Process([str(artifacts["proxy"]), "-socket", str(incoming), "-target", str(broker)],
                                    directory / "proxy.stderr")
                    add(proxy, "proxy")
                    if proxy.receive().get("kind") != "ready":
                        raise RuntimeError("traffic proxy did not become ready")
                    broker = incoming
            argv = [str(artifacts["worker"]), "-provider", workload["provider"], "-mode", workload["mode"],
                    "-agents", str(workload["agents"]), "-tool-bytes", str(workload["tool_bytes"]),
                    "-replay-bytes", str(workload["replay_bytes"]), "-socket", str(broker)]
            if url:
                argv += ["-fixture", url]
            transcript_dir = base / "transcripts"
            if workload.get("compaction"):
                argv += ["-compaction"]
            if workload.get("transcripts"):
                argv += ["-transcript-dir", str(transcript_dir)]
            if workload.get("file_tool"):
                file = base / "tool-input"
                file.write_bytes(b"x" * workload["tool_bytes"])
                argv += ["-file-tool", str(file)]
            if item["diagnostics"]:
                profiles = directory / "profiles"
                profiles.mkdir()
                argv += ["-profile-dir", str(profiles), "-events", str(directory / "events.jsonl"),
                         "-trace", str(directory / "trace.out")]
            rusage = directory / "worker.rusage" if platform.system() == "Linux" else None
            worker = Process(argv, directory / "worker.stderr", rusage_file=rusage, cwd=base)
            add(worker, "launcher" if rusage else "client")
            ready = worker.receive()
            if rusage:
                add(None, "client", worker.target_pid())
            row["ready"] = ready
            for queue, model in zip(ready.get("inboxes", []), ready.get("models", [])):
                models_by_queue[queue] = [model]
            if workload["scenario"] == "fanout":
                created = worker.call(kind="create_channel", name="resource-benchmark")["channel"]
                channel = worker.call(kind="subscribe", name="resource-benchmark")["channel"]
                if channel != created:
                    raise RuntimeError("subscriber joined an unexpected channel")
                models_by_queue[channel] = ready["models"]
            first = checkpoint("ready", ready)
            if admin:
                row["valkey_before"] = info(admin)
            begin("idle")
            idle = workload["idle_seconds"]
            if idle:
                time.sleep(idle)
            idle_after = checkpoint("idle")
            for field in ["peek_calls", "consume_calls"]:
                if first["worker"]["stats"][field] != idle_after["worker"]["stats"][field]:
                    raise RuntimeError("periodic inbox reads during idle")
            begin("active")
            scenario = workload["scenario"]
            if scenario in ["history", "growth", "burst"]:
                previous = 0
                for rounds in workload.get("checkpoints", [workload["rounds"]]):
                    start(rounds - previous)
                    if scenario == "burst":
                        for size in [1024, 16384]:
                            for urgency in [1, 2]:
                                publish(agent_ids=ready["ids"][:workload["active"]], count=16,
                                        bytes=size, urgency=urgency, batch=f"burst-{size}-{urgency}")
                    worker.call(kind="release")
                    if publications:
                        wait_deliveries(url, publications)
                    reply = worker.call(kind="wait")
                    checkpoint(f"rounds-{rounds}", reply)
                    snapshot = fixture_get(url, "/verify") if url else None
                    validate_workload(workload, reply, snapshot, rounds=rounds)
                    previous = rounds
            elif scenario == "fanout":
                for size in [1024, 16384]:
                    publish(channel=channel, count=32, bytes=size, urgency=2, batch=f"fanout-{size}")
                    wait_deliveries(url, publications)
                    worker.call(kind="wait")
            elif scenario == "targeted":
                for sequence in range(6):
                    publish(agent_ids=[ready["ids"][sequence % workload["agents"]]], count=1,
                            bytes=16384, urgency=1, batch=f"targeted-{sequence}")
                    wait_deliveries(url, publications)
                    worker.call(kind="wait")
            begin("retained")
            retained = checkpoint("retained", worker.call(kind="wait"))
            if url:
                row["fixture"] = fixture_get(url, "/verify")
                validate_deliveries(row["fixture"], publications, models_by_queue)
            validate_workload(workload, retained["worker"], row.get("fixture"))
            row["publications"] = publications
            row["publication_ledger"] = publication_ledger(publications)
            if admin:
                row["valkey_after"] = info(admin)
                row["valkey_delta"] = valkey_delta(row["valkey_before"], row["valkey_after"])
            if item["diagnostics"]:
                checkpoint("retained-gc", worker.call(kind="retained-gc"))
            begin("cleanup")
            checkpoint("released", worker.call(kind="release-sessions"))
            if item["diagnostics"]:
                checkpoint("after-release-gc", worker.call(kind="after-release-gc"))
            last = row["checkpoints"]["released"]
            row["process_totals"] = {role: process_delta(sample, last["processes"][role],
                                                        last["monotonic_seconds"] - first["monotonic_seconds"])
                                     for role, sample in first["processes"].items()}
            row["transcript_bytes"] = sum(p.stat().st_size for p in transcript_dir.rglob("*") if p.is_file())
            if workload.get("transcripts") and not row["transcript_bytes"]:
                raise RuntimeError("transcript workload wrote no output")
            if proxy:
                row["proxy"] = proxy.call(kind="stats")["stats"]
            row["closed"] = worker.call(kind="close")
            row["client_exit_high_water_rss_bytes"] = worker.reap()
            if worker.proc.returncode != 0:
                raise RuntimeError(f"worker exited {worker.proc.returncode}")
            row["valid"] = True
        except Exception as exc:
            row["error"] = f"{type(exc).__name__}: {exc}"
        finally:
            cleanup_errors = []
            try:
                row["phases"] = monitor.finish()
            except Exception as exc:
                row["phases"] = monitor.phases
                cleanup_errors.append(f"sampler: {exc}")
            for connection in reversed(connections):
                try:
                    connection.close()
                except Exception as exc:
                    cleanup_errors.append(f"connection: {exc}")
            for process in reversed(processes):
                try:
                    process.stop()
                except Exception as exc:
                    cleanup_errors.append(f"process {process.pid}: {exc}")
            if cleanup_errors:
                row["valid"] = False
                row["cleanup_errors"] = cleanup_errors
            write_json(directory / "result.json", row)
    return row


def run_queue(args, item, directory, artifacts):
    workload = item["case"]
    row = {**item, "valid": False, "pids": {}, "phases": {}, "checkpoints": {}}
    nested = SimpleNamespace(output=directory, worker=artifacts["queue"], service=artifacts.get("service"),
                             valkey=args.valkey, idle_seconds=12, profile=False)
    monitor = ResourceMonitor(capture_io=True)
    try:
        raw = queue_trial(nested, workload["mode"], workload["shape"], workload["body_bytes"], item["repeat"], 0,
                          monitor=monitor)
        row.update(queue=raw, valid=raw["valid"], phases=raw["phases"],
                   client_exit_high_water_rss_bytes=raw.get("client_exit_high_water_rss"))
        row["pids"] = {role: {"pid": pid, "created": monitor.created[pid]}
                       for role, pid in raw["pids"].items()}
        row["os_checkpoints"] = monitor.os_checkpoints
        first, last = monitor.os_checkpoints["ready"], monitor.os_checkpoints["after_empty"]
        duration = sum(phase["seconds"] for name, phase in raw["phases"].items() if name not in ["startup", "shutdown"])
        row["process_totals"] = {role: process_delta(sample, last[role], duration) for role, sample in first.items()}
        before, after = raw["snapshots"]["ready"], raw["snapshots"]["after_empty"]
        if "valkey" in before:
            row["valkey_delta"] = valkey_delta(before["valkey"], after["valkey"])
            row["valkey_delta"]["observer_info_requests"] = 4
    except Exception as exc:
        row["error"] = str(exc)
        evidence = directory / "trial-000" / "result.json"
        if evidence.exists():
            row["queue"] = json.loads(evidence.read_text())
    write_json(directory / "result.json", row)
    return row


def source_digest():
    digest = hashlib.sha256()
    excluded = {".git", ".venv", "node_modules", "vendor", "bin"}
    for folder, dirs, files in os.walk(ROOT):
        dirs[:] = sorted(d for d in dirs if d not in excluded and not d.startswith("."))
        for name in sorted(files):
            if not (name.endswith(".go") or name in ["go.mod", "go.sum"]):
                continue
            path = Path(folder) / name
            digest.update(str(path.relative_to(ROOT)).encode() + b"\0" + path.read_bytes())
    return digest.hexdigest()


def prepare_artifacts(args, planned):
    directory = args.output / "artifacts"
    directory.mkdir()
    needed = {"worker": ("./experiments/broker/integrated", args.worker)}
    if any(c["mode"] in ["remote", "bare"] for c in planned):
        needed["service"] = ("./code/broker/cli", args.service)
    if any(c["scenario"] == "queue" for c in planned):
        needed["queue"] = ("./experiments/broker/queue", args.queue_worker)
    if args.diagnostics and any(c["mode"] == "remote" and c["scenario"] != "queue" for c in planned):
        needed["proxy"] = ("./experiments/broker/traffic", args.proxy)
    source_before = source_digest()
    artifacts = {}
    for name, (package, supplied) in needed.items():
        path = directory / name
        if supplied:
            shutil.copy2(supplied, path)
        else:
            subprocess.run(["go", "build", "-o", str(path), package], cwd=ROOT, check=True)
        build_info = subprocess.check_output(["go", "version", "-m", str(path)], text=True)
        go_version = subprocess.check_output(["go", "version"], text=True).split()[2]
        if build_info.splitlines()[0].rsplit(": ", 1)[-1] != go_version:
            raise ValueError(f"{name} uses a different Go toolchain")
        settings = dict(line.strip().removeprefix("build\t").split("=", 1) for line in build_info.splitlines()
                        if line.strip().startswith("build\t") and "=" in line)
        if settings.get("-race") == "true":
            raise ValueError("race-instrumented binaries cannot be resource baselines")
        artifacts[name] = {"file": str(path.relative_to(args.output)), "sha256": sha256(path),
                           "build_info": build_info, "build_settings": settings}
    if source_before != source_digest():
        raise RuntimeError("Go source changed during build; rerun to freeze a consistent artifact set")
    return artifacts, source_before


def freeze_harness(output):
    folder = output / "artifacts" / "harness"
    folder.mkdir()
    manifest = {}
    for name in ["resources.py", "resources_report.py", "integrated_measure.py", "integrated_summarize.py",
                 "queue_measure.py", "measure.py", "summarize.py"]:
        source = HERE / name
        shutil.copy2(source, folder / name)
        manifest[name] = sha256(folder / name)
    return manifest


def execute_schedule(args, ordered, variants):
    rows, failure = [], None
    for index, item in enumerate(ordered):
        print(f"{index+1}/{len(ordered)} {item['variant']} {item['case']['name']}" +
              (" diagnostic" if item["diagnostics"] else ""), flush=True)
        if failure:
            row = {**item, "valid": False, "error": "not run after earlier invalid trial: " + failure}
            directory = args.output / f"trial-{index:04d}"
            directory.mkdir()
            write_json(directory / "result.json", row)
        else:
            row = run_trial(args, item, index, variants[item["variant"]])
            if row["valid"]:
                try:
                    validate_trial(row)
                except (ValueError, KeyError, TypeError) as exc:
                    row["valid"] = False
                    row["error"] = "invalid measurement: " + str(exc)
                    write_json(args.output / f"trial-{index:04d}" / "result.json", row)
            if not row["valid"]:
                failure = row.get("error") or str(row.get("cleanup_errors"))
        rows.append(row)
    return rows


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--suite", choices=["quick", "full"], default="quick")
    parser.add_argument("--case", action="append", default=[])
    parser.add_argument("--output", type=Path)
    parser.add_argument("--valkey", type=Path)
    parser.add_argument("--compare", type=Path, help="prior output directory with frozen artifacts and manifest.json")
    parser.add_argument("--diagnostics", action="store_true")
    parser.add_argument("--repeats", type=int)
    for name in ["worker", "service", "queue-worker", "proxy"]:
        parser.add_argument("--" + name, type=Path)
    args = parser.parse_args(argv)
    planned = cases(args.suite)
    if args.case:
        aliases = {"history-four-remote": "history-openai-4-remote", "history-one-remote": "history-openai-1-remote"}
        selected = {aliases.get(name, name) for name in args.case}
        catalog = cases("full") + cases("quick") if args.suite == "quick" else cases("quick") + cases("full")
        planned = list({c["name"]: c for c in catalog if c["name"] in selected}.values())
        if {c["name"] for c in planned} != selected:
            parser.error("unknown case(s): " + ", ".join(selected - {c["name"] for c in planned}))
    repeats = args.repeats if args.repeats is not None else (1 if args.suite == "quick" else 3)
    if repeats < 1:
        parser.error("repeats must be positive")
    if args.suite == "full" or any(c["mode"] in ["remote", "bare"] for c in planned):
        if not args.valkey or not args.valkey.is_file() or not os.access(args.valkey, os.X_OK):
            parser.error("full/remote suite requires --valkey pointing to an executable; it is never skipped")
    if args.valkey:
        args.valkey = args.valkey.resolve()
    args.output = (args.output or HERE / "results" / time.strftime("resources-%Y%m%d-%H%M%S")).resolve()
    args.output.mkdir(parents=True, exist_ok=False)
    artifacts, source = prepare_artifacts(args, planned)
    manifest = {"schema_version": 1, "cases": planned, "suite": args.suite, "repeats": repeats,
                "go": subprocess.check_output(["go", "version"], text=True).strip(),
                "go_env": json.loads(subprocess.check_output(["go", "env", "-json", "GOOS", "GOARCH", "CGO_ENABLED"], text=True)),
                "platform": platform.platform(), "architecture": platform.machine(), "logical_cpus": os.cpu_count(),
                "psutil": psutil.__version__, "python": platform.python_version(),
                "runtime_environment": {k: os.environ.get(k) for k in ["GOGC", "GOMEMLIMIT", "GOMAXPROCS", "GOFLAGS"]},
                "valkey": subprocess.check_output([str(args.valkey), "--version"], text=True).strip() if args.valkey else None,
                "valkey_sha256": sha256(args.valkey) if args.valkey else None,
                "source_sha256": source, "artifacts": artifacts, "harness": freeze_harness(args.output)}
    write_json(args.output / "manifest.json", manifest)
    variants = {"candidate": {name: args.output / value["file"] for name, value in artifacts.items()}}
    if args.compare:
        baseline = json.loads((args.compare / "manifest.json").read_text())
        baseline["directory"] = str(args.compare.resolve())
        compare_manifests(baseline, manifest)
        variants["baseline"] = {name: args.compare.resolve() / value["file"] for name, value in baseline["artifacts"].items()}
        write_json(args.output / "baseline-manifest.json", baseline)
    ordered = schedule(planned, repeats, bool(args.compare), args.diagnostics)
    write_json(args.output / "schedule.json", ordered)
    rows = execute_schedule(args, ordered, variants)
    report = summarize(rows, ordered)
    write_json(args.output / "summary.json", report)
    (args.output / "report.md").write_text(markdown(report))
    print(f"{'PASS' if report['valid'] else 'FAIL'}: {args.output / 'report.md'}")
    return 0 if report["valid"] else 1


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except (OSError, RuntimeError, ValueError, subprocess.CalledProcessError) as exc:
        print(f"resource suite failed: {exc}", file=sys.stderr)
        raise SystemExit(1)
