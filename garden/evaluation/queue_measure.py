#!/usr/bin/env python3
"""Queue-only resource attribution, including a bare durable Valkey Streams control.

The Python bare workload is a primitive lower bound, not a feature-equivalent
queue implementation. Controller CPU/RAM are excluded. No LLM or SDK session runs.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import socket
import subprocess
import tempfile
import time

from integrated_measure import Monitor, Process


class RESP:
    """Persistent measurement-only connection; never used by production code."""

    def __init__(self, path):
        self.socket = socket.socket(socket.AF_UNIX)
        self.socket.settimeout(10)
        try:
            self.socket.connect(str(path))
            self.reader = self.socket.makefile("rb")
        except BaseException:
            self.socket.close()
            raise

    def close(self):
        self.reader.close()
        self.socket.close()

    def command(self, *args):
        encoded = [a if isinstance(a, bytes) else str(a).encode() for a in args]
        request = [f"*{len(args)}\r\n".encode()]
        for arg in encoded:
            request.extend([f"${len(arg)}\r\n".encode(), arg, b"\r\n"])
        self.socket.sendall(b"".join(request))
        return read_resp(self.reader)


def read_resp(reader):
    line = reader.readline(1 << 20)
    if not line.endswith(b"\r\n"):
        raise RuntimeError("truncated RESP line")
    kind, value = line[:1], line[1:-2]
    if kind == b"+":
        return value
    if kind == b"-":
        raise RuntimeError(f"Valkey error: {value!r}")
    if kind == b":":
        return int(value)
    if kind in [b"$", b"*"]:
        size = int(value)
        if size == -1:
            return None
        if size < 0 or size > 16 << 20:
            raise RuntimeError("invalid RESP size")
        if kind == b"*":
            return [read_resp(reader) for _ in range(size)]
        data = reader.read(size)
        if len(data) != size or reader.read(2) != b"\r\n":
            raise RuntimeError("truncated RESP bulk value")
        return data
    raise RuntimeError(f"unsupported RESP type: {kind!r}")


def info(client):
    result = {}
    for line in client.command("INFO", "ALL").decode().splitlines():
        if ":" in line and not line.startswith("#"):
            key, value = line.split(":", 1)
            result[key] = value
    return result


def verify_config(client):
    values = client.command("CONFIG", "GET", "appendonly", "appendfsync", "no-appendfsync-on-rewrite", "port")
    config = {values[i].decode(): values[i + 1].decode() for i in range(0, len(values), 2)}
    expected = {"appendonly": "yes", "appendfsync": "always", "no-appendfsync-on-rewrite": "no", "port": "0"}
    if config != expected:
        raise RuntimeError(f"durability/transport configuration mismatch: {config}")
    return config


def body(sequence, size):
    return f"{sequence:08d}:".encode() + bytes([ord("a") + sequence % 26]) * (size - 9)


def validate_entries(entries, ids, start, size, maximum):
    if not isinstance(entries, list) or not entries or len(entries) > maximum:
        raise RuntimeError("empty or oversized bare read")
    for offset, entry in enumerate(entries):
        i = start + offset
        if i >= len(ids) or entry != [ids[i], [b"body", body(i, size)]]:
            raise RuntimeError(f"bare delivery identity/order/body mismatch at {i}")


def bare_fill(client, size, count):
    ids = []
    start = time.perf_counter()
    for i in range(count):
        message_id = client.command("XADD", "queue", "*", "body", body(i, size))
        if not isinstance(message_id, bytes) or not message_id or message_id in ids:
            raise RuntimeError("invalid or repeated bare message ID")
        ids.append(message_id)
    return {"count": count, "seconds": time.perf_counter() - start}, ids


def bare_drain(client, size, ids):
    start, consumed = time.perf_counter(), 0
    maximum = min(64, (256 << 10) // size)
    while consumed < len(ids):
        entries = client.command("XRANGE", "queue", "-", "+", "COUNT", maximum)
        validate_entries(entries, ids, consumed, size, maximum)
        if client.command("XDEL", "queue", *(entry[0] for entry in entries)) != len(entries):
            raise RuntimeError("bare delete count mismatch")
        consumed += len(entries)
    if client.command("XLEN", "queue") != 0:
        raise RuntimeError("bare messages remain after drain")
    return {"count": consumed, "seconds": time.perf_counter() - start}


def bare_empty(client):
    start = time.perf_counter()
    for _ in range(128):
        if client.command("XRANGE", "queue", "-", "+", "COUNT", 64) != []:
            raise RuntimeError("bare empty read was nonempty")
    return {"count": 128, "seconds": time.perf_counter() - start}


def connect_ready(path, process):
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        if process.proc.poll() is not None:
            raise RuntimeError("Valkey exited before readiness")
        try:
            client = RESP(path)
            if client.command("PING") != b"PONG":
                client.close()
                raise RuntimeError("invalid Valkey readiness response")
            return client
        except OSError:
            time.sleep(.02)
    raise RuntimeError("Valkey readiness timeout")


def sha256(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def trial(args, mode, scenario, size, repeat, index, monitor=None):
    directory = args.output / f"trial-{index:03d}"
    directory.mkdir()
    result = {"mode": mode, "scenario": scenario, "body_bytes": size, "repeat": repeat,
              "publications": 128 if scenario == "direct" else 64,
              "recipients": 1 if scenario == "direct" else 32, "profiled": args.profile,
              "pids": {}, "snapshots": {}, "operations": {}}
    monitor = monitor if monitor is not None else Monitor()
    processes, connections = [], []
    worker = service = valkey = admin = bare = None
    with tempfile.TemporaryDirectory(prefix="zq-", dir="/tmp") as temporary:
        base = Path(temporary)
        try:
            garden_socket = base / "garden.sock"
            valkey_socket = base / "data" / "v.sock"
            if mode == "remote":
                service = Process([str(args.service), "-socket", str(garden_socket), "-data", str(base / "data"),
                                   "-valkey", str(args.valkey)], directory / "garden.stderr")
                processes.append(service)
                monitor.add(service.pid, "service")
                result["pids"]["service"] = service.pid
                if not service.line(timeout=30).startswith("Zenloop Garden ready:"):
                    raise RuntimeError("invalid Garden readiness response")
                admin = RESP(valkey_socket)
                connections.append(admin)
                valkey_pid = int(info(admin)["process_id"])
                monitor.add(valkey_pid, "valkey")
                result["pids"]["valkey"] = valkey_pid
            elif mode == "bare":
                valkey_socket = base / "v.sock"
                valkey = Process([str(args.valkey), "--port", "0", "--unixsocket", str(valkey_socket),
                                  "--unixsocketperm", "600", "--dir", str(base), "--save", "", "--appendonly", "yes",
                                  "--appendfsync", "always", "--no-appendfsync-on-rewrite", "no", "--daemonize", "no",
                                  "--logfile", str(directory / "valkey.log")], directory / "valkey.stderr")
                processes.append(valkey)
                monitor.add(valkey.pid, "valkey")
                result["pids"]["valkey"] = valkey.pid
                admin = connect_ready(valkey_socket, valkey)
                connections.append(admin)
                bare = RESP(valkey_socket)
                connections.append(bare)
            if admin:
                result["verified_valkey_config"] = verify_config(admin)
            if mode != "bare":
                command = [str(args.worker), "-mode", mode, "-socket", str(garden_socket), "-scenario", scenario,
                           "-bytes", str(size), "-count", str(result["publications"])]
                if args.profile:
                    command += ["-profile-dir", str(directory / "profiles")]
                rusage = directory / "worker.rusage" if platform.system() == "Linux" else None
                worker = Process(command, directory / "worker.stderr", rusage_file=rusage)
                processes.append(worker)
                monitor.add(worker.pid, "launcher" if rusage else "client")
                ready = worker.receive()
                if ready.get("kind") != "ready":
                    raise RuntimeError("invalid worker readiness response")
                pid = worker.target_pid()
                if rusage:
                    monitor.add(pid, "client")
                result["pids"]["client"] = pid
                result["ready"] = ready

            def snapshot(name):
                monitor.begin(name)
                value = {}
                if worker:
                    value["worker"] = worker.call(kind="stats")
                if admin:
                    value["valkey"] = info(admin)
                result["snapshots"][name] = value

            snapshot("ready")
            monitor.begin("idle")
            time.sleep(args.idle_seconds)
            snapshot("after_idle")
            monitor.begin("fill")
            if bare:
                filled, ids = bare_fill(bare, size, result["publications"])
            else:
                filled = worker.call(kind="fill")
            if filled["count"] != result["publications"]:
                raise RuntimeError("publication count mismatch")
            result["operations"]["fill"] = filled
            snapshot("queued")
            if bare and bare.command("XLEN", "queue") != len(ids):
                raise RuntimeError("bare backlog count mismatch")
            monitor.begin("drain")
            drained = bare_drain(bare, size, ids) if bare else worker.call(kind="drain")
            if drained["count"] != result["publications"] * result["recipients"]:
                raise RuntimeError("delivery count mismatch")
            result["operations"]["drain"] = drained
            snapshot("drained")
            monitor.begin("empty")
            result["operations"]["empty"] = bare_empty(bare) if bare else worker.call(kind="empty")
            if result["operations"]["empty"]["count"] != 128:
                raise RuntimeError("empty read count mismatch")
            snapshot("after_empty")
            monitor.begin("shutdown")
            if worker:
                worker.send({"kind": "close"})
                result["client_exit_high_water_rss"] = worker.reap(20)
                if worker.proc.returncode != 0:
                    raise RuntimeError(f"worker exited with {worker.proc.returncode}")
            if service:
                service.proc.terminate()
                result["service_process_tree_exit_high_water_rss"] = service.reap(20)
                if service.proc.returncode != 0:
                    raise RuntimeError(f"Garden exited with {service.proc.returncode}")
            if valkey:
                valkey.proc.terminate()
                result["valkey_exit_high_water_rss"] = valkey.reap(20)
                if valkey.proc.returncode != 0:
                    raise RuntimeError(f"Valkey exited with {valkey.proc.returncode}")
            result["valid"] = True
        except BaseException as exc:
            result["valid"] = False
            result["error"] = str(exc)
            raise
        finally:
            cleanup_errors = []
            for connection in reversed(connections):
                try:
                    connection.close()
                except Exception as exc:
                    cleanup_errors.append(str(exc))
            for process in reversed(processes):
                try:
                    process.stop()
                except Exception as exc:
                    cleanup_errors.append(str(exc))
            try:
                result["phases"] = monitor.finish()
            except Exception as exc:
                cleanup_errors.append(str(exc))
            if cleanup_errors:
                result["valid"] = False
                result["cleanup_errors"] = cleanup_errors
            (directory / "result.json").write_text(json.dumps(result, indent=2) + "\n")
            if cleanup_errors:
                raise RuntimeError(f"cleanup/measurement failed: {cleanup_errors}")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--worker", required=True, type=Path)
    parser.add_argument("--service", required=True, type=Path)
    parser.add_argument("--valkey", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--modes", default="bare,embedded,remote")
    parser.add_argument("--scenarios", default="direct,fanout")
    parser.add_argument("--sizes", default="1024,16384")
    parser.add_argument("--repeats", type=int, default=3)
    parser.add_argument("--idle-seconds", type=float, default=12)
    parser.add_argument("--profile", action="store_true")
    args = parser.parse_args()
    modes, scenarios, sizes = args.modes.split(","), args.scenarios.split(","), [int(s) for s in args.sizes.split(",")]
    if not modes or not set(modes) <= {"bare", "embedded", "remote"} or not scenarios or not set(scenarios) <= {"direct", "fanout"} or not sizes or not set(sizes) <= {1024, 16384} or args.repeats < 1 or not 0 <= args.idle_seconds <= 60:
        parser.error("invalid cases, repeats or idle duration")
    for name in ["worker", "service", "valkey"]:
        path = getattr(args, name).resolve(strict=True)
        if not path.is_file() or not os.access(path, os.X_OK):
            parser.error(f"{name} must be an executable file")
        setattr(args, name, path)
    if any(os.environ.get(name) for name in ["GOGC", "GOMEMLIMIT", "GOMAXPROCS"]):
        parser.error("unset Go runtime tuning variables for comparable measurements")
    args.output = args.output.resolve()
    args.output.mkdir(parents=True, exist_ok=False)
    metadata = {"platform": platform.platform(), "python": platform.python_version(),
                "go": subprocess.check_output(["go", "version"], text=True).strip(),
                "arguments": {key: str(value) if isinstance(value, Path) else value for key, value in vars(args).items()},
                "binary_sha256": {name: sha256(getattr(args, name)) for name in ["worker", "service", "valkey"]},
                "durability": "AOF appendfsync always; no-appendfsync-on-rewrite no",
                "limitations": ["Bare Streams are a primitive lower bound, not equivalent queue semantics.",
                                "Bare operations execute in Python; controller CPU and memory are excluded.",
                                "All RSS includes runtime/executable overhead; summed RSS double-counts shared pages.",
                                "This queue-only matrix does not measure integrated Zenloop resource usage."]}
    (args.output / "metadata.json").write_text(json.dumps(metadata, indent=2) + "\n")
    results = []
    for repeat in range(args.repeats):
        for mode in modes:
            for scenario in scenarios:
                if mode == "bare" and scenario != "direct":
                    continue
                for size in sizes:
                    print(f"{repeat + 1}/{args.repeats}: {mode} {scenario} {size}", flush=True)
                    results.append(trial(args, mode, scenario, size, repeat, len(results)))
                    (args.output / "results.json").write_text(json.dumps(results, indent=2) + "\n")


if __name__ == "__main__":
    main()
