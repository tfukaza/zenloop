#!/usr/bin/env python3
"""Phase 4 SDK/provider/tool/messaging resource measurements. Never calls a real LLM.

Inspired by Kaleado/nqueue and Kaleado/nchat; independently implemented.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import selectors
import signal
import subprocess
import tempfile
import threading
import time
import urllib.request

import psutil

from measure import info, rewrite, stats as basic_stats
from integrated_summarize import case_key, summarize

ROOT = Path(__file__).resolve().parents[2]


def stats(pid):
    result = basic_stats(pid)
    try:
        result["tcp_connections"] = len(psutil.Process(pid).net_connections(kind="tcp"))
    except (psutil.AccessDenied, psutil.NoSuchProcess, NotImplementedError):
        result["tcp_connections"] = None
    return result


class Process:
    def __init__(self, argv, log, rusage_file=None, *, cwd=None):
        self.rusage_file = rusage_file
        self.launcher_high_water_rss = None
        if rusage_file is not None:
            argv = ["/usr/bin/time", "-q", "-f", "%M", "-o", str(rusage_file)] + argv
        self.log = log.open("wb")
        try:
            self.proc = subprocess.Popen(argv, cwd=cwd, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                         stderr=self.log, start_new_session=True)
        except Exception:
            self.log.close()
            raise
        self.created = psutil.Process(self.pid).create_time()
        self.reaped = False
        self.buffer = b""

    @property
    def pid(self):
        return self.proc.pid

    def send(self, value):
        self.proc.stdin.write(json.dumps(value).encode() + b"\n")
        self.proc.stdin.flush()

    def line(self, timeout=120):
        deadline = time.monotonic() + timeout
        with selectors.DefaultSelector() as selector:
            selector.register(self.proc.stdout, selectors.EVENT_READ)
            while b"\n" not in self.buffer:
                remaining = deadline - time.monotonic()
                if remaining <= 0 or not selector.select(remaining):
                    raise RuntimeError(f"process {self.pid}: response timeout")
                data = os.read(self.proc.stdout.fileno(), 65536)
                if not data:
                    raise RuntimeError(f"process {self.pid} exited or closed stdout; see {self.log.name}")
                self.buffer += data
        line, self.buffer = self.buffer.split(b"\n", 1)
        return line.decode()

    def receive(self):
        result = json.loads(self.line())
        if result.get("error"):
            raise RuntimeError(f"process {self.pid}: {result['error']}")
        return result

    def call(self, **command):
        self.send(command)
        return self.receive()

    def target_pid(self):
        if self.rusage_file is None:
            return self.pid
        children = psutil.Process(self.pid).children()
        if len(children) != 1:
            raise RuntimeError("GNU time must own exactly one measurement child")
        return children[0].pid

    def owns_group(self):
        if self.reaped or self.proc.returncode is not None:
            self.reaped = True
            return False
        try:
            owned = psutil.Process(self.pid).create_time() == self.created
        except psutil.NoSuchProcess:
            owned = False
        if not owned:
            self.reaped = True
        return owned

    def wait_exited(self, timeout):
        deadline = time.monotonic() + timeout
        while self.owns_group():
            try:
                if psutil.Process(self.pid).status() == psutil.STATUS_ZOMBIE:
                    return
            except psutil.NoSuchProcess:
                self.reaped = True
                break
            if time.monotonic() >= deadline:
                raise RuntimeError(f"process {self.pid}: shutdown timeout")
            time.sleep(.01)
        raise ChildProcessError(f"process {self.pid}: ownership lost before reap")

    def signal_group(self, sig):
        if not self.owns_group():
            return
        try:
            os.killpg(self.pid, sig)
        except ProcessLookupError:
            pass
        except PermissionError:
            # Darwin may return EPERM when the reserved group contains only zombies.
            if self.live_group_members():
                raise

    def live_group_members(self):
        members = []
        for process in psutil.process_iter(["pid", "status"]):
            try:
                if os.getpgid(process.pid) == self.pid and process.info["status"] != psutil.STATUS_ZOMBIE:
                    members.append(process.pid)
            except (ProcessLookupError, PermissionError, psutil.NoSuchProcess):
                continue
        return members

    def reap(self, timeout=15):
        self.wait_exited(timeout)
        # Keep the zombie leader's PID reserved until every group signal is done.
        self.signal_group(signal.SIGKILL)
        _, status, usage = os.wait4(self.pid, 0)
        self.proc.returncode = os.waitstatus_to_exitcode(status)
        self.reaped = True
        peak = int(usage.ru_maxrss) * (1024 if platform.system() == "Linux" else 1)
        if self.rusage_file is not None:
            self.launcher_high_water_rss = peak
            value = self.rusage_file.read_text().strip()
            if not value.isascii() or not value.isdigit() or int(value) <= 0:
                raise RuntimeError("missing or invalid GNU time child high-water RSS")
            return int(value) * 1024
        return peak

    def stop(self):
        try:
            if not self.owns_group():
                return
            self.signal_group(signal.SIGTERM)
            try:
                self.wait_exited(12)
            except ChildProcessError:
                return
            except RuntimeError:
                pass
            self.signal_group(signal.SIGKILL)
            self.proc.wait(timeout=12)
            self.reaped = True
        finally:
            for stream in [self.proc.stdin, self.proc.stdout, self.log]:
                try:
                    stream.close()
                except BrokenPipeError:
                    pass


def container_memory():
    path = Path("/sys/fs/cgroup/memory.current")
    return int(path.read_text()) if path.exists() else None


class Monitor:
    """Sample all roles continuously, including construction and shutdown."""
    def __init__(self):
        self.roles, self.phases = {}, {}
        self.created = {}
        self.lock, self.stop = threading.Lock(), threading.Event()
        self.error = None
        self.current = None
        self.begin("startup")
        self.thread = threading.Thread(target=self.loop)
        self.thread.start()

    def add(self, pid, role):
        with self.lock:
            self.roles[pid] = role
            self.created[pid] = psutil.Process(pid).create_time()
            sample = self.sample_locked()
            if str(pid) in sample:
                self.phases[self.current]["first"][str(pid)] = sample[str(pid)]

    def sample_locked(self):
        phase = self.phases[self.current]
        if abs((time.time() - self.wall_began) - (time.monotonic() - self.began)) > 2:
            raise RuntimeError("host suspend or wall-clock discontinuity invalidated measurement")
        current, children = {}, 0
        for pid, role in list(self.roles.items()):
            try:
                process = psutil.Process(pid)
                if process.create_time() != self.created[pid]:
                    continue
                cpu = process.cpu_times()
                rss = process.memory_info().rss
                current[str(pid)] = {"rss": rss, "cpu": cpu.user + cpu.system}
                phase["peak_rss"][str(pid)] = max(phase["peak_rss"].get(str(pid), 0), rss)
                if role == "service":
                    for child in process.children(recursive=True):
                        if child.pid not in self.roles:
                            try:
                                children += child.memory_info().rss
                            except psutil.NoSuchProcess:
                                pass
            except psutil.NoSuchProcess:
                pass
        runtime_rss = sum(v["rss"] for pid, v in current.items() if self.roles[int(pid)] not in ["fixture", "launcher"]) + children
        phase["simultaneous_runtime_peak_rss"] = max(phase["simultaneous_runtime_peak_rss"], runtime_rss)
        phase["simultaneous_with_fixture_peak_rss"] = max(phase["simultaneous_with_fixture_peak_rss"], sum(v["rss"] for v in current.values()) + children)
        phase["rewrite_children_peak_rss"] = max(phase["rewrite_children_peak_rss"], children)
        launcher_rss = sum(v["rss"] for pid, v in current.items() if self.roles[int(pid)] == "launcher")
        phase["launcher_peak_rss"] = max(phase.get("launcher_peak_rss", 0), launcher_rss)
        memory = container_memory()
        if memory is not None:
            phase["container_current_peak_bytes"] = max(phase.get("container_current_peak_bytes", 0), memory)
        phase["last"] = current
        return current

    def begin(self, name):
        with self.lock:
            if self.current is not None:
                self.sample_locked()
                self.phases[self.current]["seconds"] = time.monotonic() - self.began
            self.current, self.began, self.wall_began = name, time.monotonic(), time.time()
            self.phases[name] = {"peak_rss": {}, "simultaneous_runtime_peak_rss": 0,
                                 "simultaneous_with_fixture_peak_rss": 0,
                                 "rewrite_children_peak_rss": 0, "first": {}, "last": {}}
            self.phases[name]["first"] = self.sample_locked()

    def loop(self):
        try:
            while not self.stop.wait(.02):
                with self.lock:
                    self.sample_locked()
        except Exception as exc:
            self.error = exc

    def finish(self):
        self.stop.set()
        self.thread.join()
        with self.lock:
            self.sample_locked()
            self.phases[self.current]["seconds"] = time.monotonic() - self.began
        if self.error:
            raise self.error
        return self.phases


def fixture_get(url, endpoint, check=True):
    with urllib.request.urlopen(url + endpoint, timeout=120) as response:
        result = json.load(response)
    if check and (result.get("error") or result.get("errors")):
        raise RuntimeError(f"fixture {endpoint}: {result}")
    return result


def worker_stats(workers):
    for worker in workers:
        worker.send({"kind": "stats"})
    return [worker.receive() for worker in workers]


def run_work(workers, active, rounds, blocked=False):
    for worker in workers:
        worker.send({"kind": "start", "active": active, "rounds": rounds, "block": blocked})
    for worker in workers:
        worker.receive()
    if blocked:
        for worker in workers:
            worker.call(kind="wait-blocked")


def wait_workers(workers):
    for worker in workers:
        worker.send({"kind": "wait"})
    return [worker.receive() for worker in workers]


def wait_deliveries(url, publications):
    count = sum(publication["recipients"] for publication in publications)
    fixture_get(url, f"/wait-observations?count={count}")


def validate_deliveries(fixture, publications, models_by_queue):
    expected = {}
    for publication in publications:
        if publication["recipients"] != len(models_by_queue[publication["queue"]]):
            raise RuntimeError("publication recipient count changed")
        for model in models_by_queue[publication["queue"]]:
            expected[publication["id"], model] = publication
    actual = {}
    for observation in fixture.get("observations", []):
        key = observation["message_id"], observation["model"]
        if key in actual:
            raise RuntimeError("duplicate fixture delivery observation")
        actual[key] = observation
    if set(actual) != set(expected):
        raise RuntimeError(f"delivery mismatch: missing {len(set(expected)-set(actual))}, unexpected {len(set(actual)-set(expected))}")
    for key, publication in expected.items():
        observation = actual[key]
        if observation["from"] != publication["from"] or observation["queue"] != publication["queue"]:
            raise RuntimeError("delivery sender/original destination changed")
        if observation["sent_ns"] != publication["sent_ns"] or observation["seen_ns"] < observation["sent_ns"]:
            raise RuntimeError("invalid delivery timestamps")
        if observation["bytes"] != publication["bytes"] or observation["sequence"] != publication["sequence"]:
            raise RuntimeError("delivery body length or sequence changed")


def trial(args, case, repeat, index):
    logs = args.output / f"trial-{index:04d}"
    logs.mkdir()
    processes, workers, ready = [], [], []
    publications, models_by_queue = [], {}
    monitor = Monitor()
    row = {"case": case, "repeat": repeat, "client_pids": [], "service_pid": None,
           "valkey_pid": None, "launcher_pids": [], "closed": [], "phases": {}}
    with tempfile.TemporaryDirectory(prefix="zg4-", dir="/tmp") as temporary:
        base = Path(temporary)
        try:
            fixture = Process([str(args.worker), "-role", "fixture"], logs / "fixture.stderr")
            processes.append(fixture)
            monitor.add(fixture.pid, "fixture")
            row["fixture_pid"] = fixture.pid
            url = fixture.receive()["url"]
            broker = base / "broker.sock"
            valkey_socket = base / "data" / "v.sock"
            if case["mode"] == "remote":
                service = Process([str(args.service), "-socket", str(broker), "-data", str(base / "data"),
                                   "-valkey", args.valkey], logs / "service.stderr")
                processes.append(service)
                monitor.add(service.pid, "service")
                row["service_pid"] = service.pid
                if not service.line().startswith("zlc-broker ready:"):
                    raise RuntimeError("service did not become ready")
                valkey_pid = int(info(valkey_socket, "server")["process_id"])
                row["valkey_pid"] = valkey_pid
                monitor.add(valkey_pid, "valkey")
            for i in range(case["processes"]):
                argv = [str(args.worker), "-role", "worker", "-mode", case["mode"], "-provider", case["provider"],
                        "-agents", str(case["agents"]), "-socket", str(broker), "-fixture", url]
                if case["logging"]:
                    argv += ["-transcript-dir", str(base / f"transcripts-{i}")]
                if args.profile:
                    profile = logs / f"profiles-{i}"
                    profile.mkdir()
                    argv += ["-profile-dir", str(profile)]
                rusage_file = logs / f"worker-{i}.rusage" if platform.system() == "Linux" else None
                worker = Process(argv, logs / f"worker-{i}.stderr", rusage_file=rusage_file, cwd=base)
                processes.append(worker)
                workers.append(worker)
                monitor.add(worker.pid, "launcher" if rusage_file is not None else "client")
                ready.append(worker.receive())
                target = worker.target_pid()
                row["client_pids"].append(target)
                if rusage_file is not None:
                    row["launcher_pids"].append(worker.pid)
                    monitor.add(target, "client")
            row["ready"] = ready
            for item in ready:
                for queue, model in zip(item.get("inboxes", []), item["models"]):
                    models_by_queue[queue] = [model]
            channels = []
            if case["scenario"] == "fanout" and case["mode"] != "disabled":
                created = workers[0].call(kind="create_channel", name="benchmark")["channel"]
                for worker, item in zip(workers, ready):
                    channel = worker.call(kind="subscribe", name="benchmark")["channel"]
                    if channel != created:
                        raise RuntimeError("subscriber joined an unexpected channel")
                    channels.append(channel)
                    models_by_queue.setdefault(channel, []).extend(item["models"])
            row["initial_process_stats"] = {str(pid): stats(pid) for pid in monitor.roles}
            before = worker_stats(workers)
            monitor.begin("idle")
            time.sleep(args.idle_seconds if case["scenario"] == "idle" else .1)
            monitor.begin("active")
            after = worker_stats(workers)
            for first, last in zip(before, after):
                for field in ["peek_calls", "consume_calls"]:
                    if first["stats"][field] != last["stats"][field]:
                        raise RuntimeError("periodic inbox reads during idle window")
            row["idle_workers"] = {"before": before, "after": after}
            scenario = case["scenario"]
            if scenario in ["history", "logging"]:
                run_work(workers, case["active"], args.rounds)
                row["work"] = wait_workers(workers)
            elif scenario in ["burst", "scale"]:
                run_work(workers, case["active"], args.rounds, blocked=True)
                for size in [1024, 16384]:
                    if case["mode"] != "disabled":
                        for i, worker in enumerate(workers):
                            peer = ready[(i + 1) % len(workers)] if case["mode"] == "remote" else ready[i]
                            for urgency in [1, 2]:
                                reply = worker.call(kind="publish", agent_ids=peer["ids"][:case["active"]],
                                                    count=16, bytes=size, urgency=urgency,
                                                    batch=f"burst-{size}-{i}-{urgency}")
                                publications.extend(reply["publications"])
                if case["mode"] == "remote":
                    row.setdefault("rewrites", []).append(rewrite(valkey_socket))
                for worker in workers:
                    worker.call(kind="release")
                wait_deliveries(url, publications)
                row["work"] = wait_workers(workers)
            elif scenario == "fanout" and case["mode"] != "disabled":
                for size in [1024, 16384]:
                    for worker, channel in zip(workers, channels):
                        reply = worker.call(kind="publish", channel=channel, count=32, bytes=size,
                                            urgency=2, batch=f"fanout-{size}")
                        publications.extend(reply["publications"])
                    wait_deliveries(url, publications)
                    row.setdefault("work", []).append(wait_workers(workers))
            elif scenario == "sparse":
                began = time.monotonic()
                for n in range(6):
                    time.sleep(max(0, began + n * 5 - time.monotonic()))
                    if case["mode"] != "disabled":
                        worker = workers[n % len(workers)]
                        peer_index = (n + 1) % len(workers) if case["mode"] == "remote" else n % len(workers)
                        reply = worker.call(kind="publish", agent_ids=ready[peer_index]["ids"][:1], count=1,
                                            bytes=16384, urgency=1, batch=f"sparse-{n}")
                        publications.extend(reply["publications"])
                        wait_deliveries(url, publications)
                        wait_workers(workers)
                time.sleep(max(0, began + 30 - time.monotonic()))
            monitor.begin("retained")
            row["retained_workers"] = worker_stats(workers)
            time.sleep(.1)
            row["fixture"] = fixture_get(url, "/verify")
            validate_deliveries(row["fixture"], publications, models_by_queue)
            expected_tools = args.rounds * case["active"] * case["processes"]
            if row["fixture"]["tool_calls"] != expected_tools or row["fixture"]["models"] != case["agents"] * case["processes"]:
                raise RuntimeError("fixture workload count mismatch")
            if row["fixture"]["requests"] != row["fixture"]["tool_calls"] + row["fixture"]["completions"]:
                raise RuntimeError("unexpected fixture requests")
            row["publications"] = publications
            row["final_process_stats"] = {str(pid): stats(pid) for pid in monitor.roles}
            monitor.begin("shutdown")
            for worker in workers:
                worker.send({"kind": "close"})
            row["closed"] = [worker.receive() for worker in workers]
            for worker, report in zip(workers, row["closed"]):
                report["stats"]["exit_high_water_rss"] = worker.reap()
                if worker.launcher_high_water_rss is not None:
                    report["launcher_high_water_rss"] = worker.launcher_high_water_rss
                if worker.proc.returncode:
                    raise RuntimeError("worker failed during shutdown")
        except Exception as exc:
            row["error"] = str(exc)
            if "url" in locals():
                try:
                    row["fixture"] = fixture_get(url, "/stats", check=False)
                    row["failed_workers"] = worker_stats(workers)
                except Exception as evidence_error:
                    row["evidence_error"] = str(evidence_error)
        finally:
            cleanup_errors = []
            try:
                row["phases"] = monitor.finish()
            except Exception as exc:
                cleanup_errors.append(f"sampling failed: {exc}")
                row["phases"] = monitor.phases
            finally:
                for process in reversed(processes):
                    try:
                        process.stop()
                    except Exception as exc:
                        cleanup_errors.append(f"cleanup {process.pid}: {exc}")
            if cleanup_errors:
                row["error"] = "; ".join([row.get("error", "")] + cleanup_errors).lstrip("; ")
    return row


def cases(args):
    shapes = [("idle", 1, a, 0, False) for a in [1, 8, 32]]
    shapes += [("history", 1, 8, a, False) for a in [1, 4]]
    shapes += [("burst", 1, 8, 4, False), ("logging", 1, 8, 4, True)]
    shapes += [("scale", p, 4, 1, False) for p in [2, 8]]
    shapes += [("sparse", 8, 4, 0, False), ("fanout", 1, 32, 0, False)]
    return [{"scenario": scenario, "processes": processes, "agents": agents, "active": active,
             "logging": logging, "provider": provider, "mode": mode}
            for provider in args.providers.split(",") for mode in args.modes.split(",")
            for scenario, processes, agents, active, logging in shapes
            if not args.scenarios or scenario in args.scenarios.split(",")]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--valkey", required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--worker", type=Path)
    parser.add_argument("--service", type=Path)
    parser.add_argument("--repeats", type=int, default=3)
    parser.add_argument("--rounds", type=int, default=50)
    parser.add_argument("--idle-seconds", type=float, default=12)
    parser.add_argument("--providers", default="openai,anthropic,google,inception")
    parser.add_argument("--modes", default="disabled,embedded,remote")
    parser.add_argument("--scenarios", default="")
    parser.add_argument("--profile", action="store_true", help="diagnostics only; timings are instrumented")
    args = parser.parse_args()
    if args.repeats < 1 or not 1 <= args.rounds <= 50 or args.idle_seconds <= 0:
        parser.error("positive repetitions, rounds, and idle duration required")
    args.output = args.output.resolve()
    args.output.mkdir(parents=True, exist_ok=False)
    if not args.worker:
        args.worker = args.output / "integrated-probe"
        subprocess.run(["go", "build", "-o", str(args.worker), "./experiments/broker/integrated"], cwd=ROOT, check=True)
    if not args.service:
        args.service = args.output / "zlc-broker"
        subprocess.run(["go", "build", "-o", str(args.service), "./code/broker/cli"], cwd=ROOT, check=True)
    args.worker, args.service = args.worker.resolve(), args.service.resolve()
    planned = cases(args)
    if not planned:
        parser.error("no scenarios selected")
    go = subprocess.check_output(["go", "version"], text=True).strip() if os.environ.get("ZENLOOP_GO_VERSION") is None else os.environ["ZENLOOP_GO_VERSION"]
    metadata = {"platform": platform.platform(), "architecture": platform.machine(), "go": go,
                "logical_cpus": os.cpu_count(), "psutil": psutil.__version__,
                "runtime_environment": {key: os.environ.get(key) for key in ["GOGC", "GOMEMLIMIT", "GOMAXPROCS"]},
                "valkey": subprocess.check_output([args.valkey, "--version"], text=True).strip(),
                "hashes": {"worker": hashlib.sha256(args.worker.read_bytes()).hexdigest(),
                           "service": hashlib.sha256(args.service.read_bytes()).hexdigest()},
                "cases": planned, "repeats": args.repeats, "rounds": args.rounds,
                "idle_seconds": args.idle_seconds, "diagnostics": args.profile,
                "limitations": ["20ms sampling can miss transient peaks; client measurements also use OS high-water RSS",
                                "all worker modes link all four adapters and remote messaging",
                                "disabled performs no broker traffic and retains no broker message history",
                                "summed RSS double-counts shared pages; fixture is reported separately",
                                "Linux container current memory includes driver, fixture and page cache; not client RSS",
                                "Valkey rewrite children are sampled and may escape observation",
                                "synthetic HTTP/tool/reasoning workloads do not establish real model quality or API compatibility"]}
    if platform.system() == "Linux":
        metadata["worker_launcher"] = subprocess.check_output(["/usr/bin/time", "--version"], text=True).splitlines()[0]
        metadata["limitations"].append("Linux GNU time isolates child lifetime RSS from inherited Python pre-exec RSS; helper resources are separate from runtime totals and included in the with-fixture instrumentation total")
        metadata["limitations"].append("Linux client PID discovery follows worker readiness; early startup peaks remain covered by worker self-HWM and GNU time whole-lifetime HWM")
    (args.output / "metadata.json").write_text(json.dumps(metadata, indent=2))
    completed = 0
    for repeat in range(args.repeats):
        ordered = planned[repeat % len(planned):] + planned[:repeat % len(planned)]
        if repeat % 2:
            ordered = list(reversed(ordered))
        for case in ordered:
            print(f"{completed+1}/{len(planned)*args.repeats}: repeat {repeat+1} {case_key(case)}", flush=True)
            row = trial(args, case, repeat, completed)
            (args.output / f"trial-{completed:04d}" / "result.json").write_text(json.dumps(row, indent=2))
            completed += 1
            if row.get("error"):
                raise RuntimeError(f"invalid trial: {row['error']}; preserved {args.output}")
            del row
    rows = [json.loads(path.read_text()) for path in sorted(args.output.glob("trial-*/result.json"))]
    summary = summarize(rows, planned, args.repeats)
    (args.output / "summary.json").write_text(json.dumps(summary, indent=2))
    print(json.dumps({key: summary[key] for key in ["valid", "trials", "maximum_client_peak_rss"]}))
    if not summary["valid"]:
        raise SystemExit(1)


if __name__ == "__main__":
    main()
