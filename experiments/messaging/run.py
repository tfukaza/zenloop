#!/usr/bin/env python3
"""Native resource evaluation. Requires psutil, Go, and an explicit Valkey binary.

All sampling/readiness polling is in this measurement driver, never queue workers.
Inspired by Kaleado/nqueue and Kaleado/nchat; independently implemented prototypes.
"""
import argparse
import contextlib
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import queue
import socket
import statistics
import subprocess
import threading
import time

import psutil

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]


def command(address, *args):
    """Small measurement-only RESP admin helper; not the queue transport."""
    with socket.create_connection(address, timeout=3) as conn:
        conn.sendall((f"*{len(args)}\r\n" + "".join(
            f"${len(str(x).encode())}\r\n{x}\r\n" for x in args)).encode())
        stream = conn.makefile("rb")
        line = stream.readline()
        if line.startswith(b"+"):
            return line[1:-2].decode()
        if line.startswith(b"$"):
            n = int(line[1:]); data = stream.read(n)
            if stream.read(2) != b"\r\n":
                raise RuntimeError("incomplete admin response")
            return data.decode()
        raise RuntimeError(f"admin response: {line!r}")


def info(address, section):
    result = {}
    for line in command(address, "INFO", section).splitlines():
        if ":" in line and not line.startswith("#"):
            key, value = line.split(":", 1)
            result[key] = value
    return result


def process_stats(proc):
    cpu = proc.cpu_times()
    return {"rss": proc.memory_info().rss, "cpu": cpu.user + cpu.system,
            "fds": proc.num_fds(), "threads": proc.num_threads()}


class Samples:
    def __init__(self, workers, server):
        self.clients = [psutil.Process(w.proc.pid) for w in workers]
        self.server = psutil.Process(server.pid) if server else None
        self.stop = threading.Event()
        self.error = None
        self.peak = {"client_rss": 0, "server_rss": 0, "combined_rss": 0}
        self.first = self.sample()
        self.started = time.perf_counter()
        self.thread = threading.Thread(target=self.loop, daemon=True)
        self.thread.start()

    def sample(self):
        clients = [process_stats(p) for p in self.clients]
        server = process_stats(self.server) if self.server else {"rss": 0, "cpu": 0}
        current = {"client_rss": sum(x["rss"] for x in clients), "server_rss": server["rss"],
                   "combined_rss": sum(x["rss"] for x in clients) + server["rss"],
                   "client_cpu": sum(x["cpu"] for x in clients), "server_cpu": server["cpu"],
                   "client_fds": sum(x["fds"] for x in clients),
                   "client_threads": sum(x["threads"] for x in clients)}
        for key in self.peak:
            self.peak[key] = max(self.peak[key], current[key])
        return current

    def loop(self):
        try:
            while not self.stop.wait(.02):
                self.sample()
        except Exception as exc:
            self.error = exc
            self.stop.set()

    def finish(self):
        self.stop.set(); self.thread.join()
        if self.error:
            raise self.error
        last = self.sample()
        return {"seconds": time.perf_counter() - self.started, "start": self.first, "end": last,
                "peak": self.peak, "client_cpu_seconds": last["client_cpu"] - self.first["client_cpu"],
                "server_cpu_seconds": last["server_cpu"] - self.first["server_cpu"]}


class Worker:
    def __init__(self, args, log):
        self.log = open(log, "w")
        self.proc = subprocess.Popen(args, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                     stderr=self.log, text=True, bufsize=1, cwd=HERE)
        self.responses = queue.Queue()
        self.reader = threading.Thread(target=self.read_loop, daemon=True)
        self.reader.start()
        try:
            self.ready = self.read()
            if self.ready["event"] != "ready":
                raise RuntimeError(self.ready)
        except BaseException:
            with contextlib.suppress(Exception):
                self.close()
            raise

    def read_loop(self):
        try:
            for line in self.proc.stdout:
                self.responses.put(json.loads(line))
        except Exception as exc:
            self.responses.put(exc)
        finally:
            self.responses.put(RuntimeError(f"worker exited; see {self.log.name}"))

    def send(self, op, **kwargs):
        self.proc.stdin.write(json.dumps({"Op": op, **kwargs}) + "\n")
        self.proc.stdin.flush()

    def read(self):
        response = self.responses.get(timeout=45)
        if isinstance(response, Exception):
            raise response
        return response

    def close(self):
        if self.proc.poll() is None:
            with contextlib.suppress(BrokenPipeError):
                self.send("stop")
            try:
                self.proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                self.proc.kill(); self.proc.wait()
        self.reader.join(timeout=2)
        self.proc.stdin.close(); self.proc.stdout.close(); self.log.close()
        if self.proc.returncode != 0:
            raise RuntimeError(f"worker exit {self.proc.returncode}: {self.log.name}")


def exchange(workers, op, **kwargs):
    for w in workers:
        w.send(op, **kwargs)
    return [w.read() for w in workers]


def server_start(binary, output):
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0)); port = sock.getsockname()[1]
    address = ("127.0.0.1", port)
    log = open(output / "server.log", "w")
    server = subprocess.Popen([binary, "--bind", "127.0.0.1", "--port", str(port),
                               "--save", "", "--appendonly", "no", "--protected-mode", "yes"],
                              stdout=log, stderr=subprocess.STDOUT, cwd=output)
    try:
        deadline = time.monotonic() + 8
        while time.monotonic() < deadline:
            try:
                if command(address, "PING") == "PONG":
                    return server, address, log
            except OSError:
                pass
            time.sleep(.02)
        raise RuntimeError("Valkey startup timed out")
    except BaseException:
        server.terminate(); server.wait(timeout=5); log.close(); raise


def wait_receivers(address, count):
    deadline = time.monotonic() + 8
    while time.monotonic() < deadline:
        if int(info(address, "clients")["blocked_clients"]) >= count:
            return
        time.sleep(.01)
    raise RuntimeError("receivers did not enter blocking reads")


def snapshot(workers, server, address):
    sampler = Samples(workers, server)
    result = sampler.finish()["end"]
    result["workers"] = exchange(workers, "stats")
    if address:
        result["server_memory"] = info(address, "memory")
        result["server_clients"] = info(address, "clients")
    return result


def run_trial(args, mode, processes, agents, repeat):
    label = f"{mode}-p{processes}-a{agents}-r{repeat}"
    output = args.output / label; output.mkdir()
    result = {"mode": mode, "processes": processes, "agents_per_process": agents,
              "repeat": repeat, "available_host_bytes": psutil.virtual_memory().available,
              "swap": psutil.swap_memory()._asdict()}
    workers = []; server = address = log = sampler = None
    try:
        if mode.startswith("valkey"):
            server, address, log = server_start(str(args.server), output)
        for index in range(processes):
            binary = args.output / ("control" if mode == "baseline" else "worker-local" if mode == "embedded" else "worker")
            cmd = [str(binary), "-agents", str(agents)]
            if mode != "baseline":
                cmd += ["-backend", mode, "-namespace", label, "-processes", str(processes),
                        "-index", str(index), "-address", f"{address[0]}:{address[1]}" if address else "127.0.0.1:1"]
            workers.append(Worker(cmd, output / f"worker-{index}.log"))
        if address:
            wait_receivers(address, agents * processes)
        result["initialized"] = snapshot(workers, server, address)
        before_commands = info(address, "commandstats") if address else {}
        sampler = Samples(workers, server)
        time.sleep(args.idle_seconds)
        result["idle"] = sampler.finish()
        after_commands = info(address, "commandstats") if address else {}
        result["idle_commands_before"] = before_commands
        result["idle_commands_after"] = after_commands
        if mode not in ("baseline", "disabled"):
            result["workloads"] = []
            for size in (1024, 16384):
                count = max(4, math.ceil(128 / agents))
                exchange(workers, "prepare", Count=count, Size=size)
                exchange(workers, "fill", Count=count, Size=size)
                backlog = snapshot(workers, server, address)
                sampler = Samples(workers, server)
                exchange(workers, "release")
                drained = exchange(workers, "drain")
                measurement = sampler.finish()
                if sum(x["count"] for x in drained) != count*agents*processes:
                    raise RuntimeError("backlog count mismatch")
                result["workloads"].append({"kind":"backlog", "size":size, "count":count*agents*processes,
                                             "backlog":backlog, "measurement":measurement, "results":drained})
                for kind, pace in (("burst", 0), ("steady", 1000)):
                    exchange(workers, "prepare", Count=count, Size=size)
                    sampler = Samples(workers, server)
                    started = time.perf_counter()
                    rows = exchange(workers, "run", Count=count, Size=size, PaceUS=pace)
                    command_seconds = time.perf_counter() - started
                    elapsed = (max(row["finish_ns"] for row in rows) - min(row["start_ns"] for row in rows)) / 1e9
                    measurement = sampler.finish()
                    total = sum(x["count"] for x in rows)
                    if total != count*agents*processes:
                        raise RuntimeError("active count mismatch")
                    result["workloads"].append({"kind":kind,"size":size,"count":total,"seconds":elapsed,"command_seconds":command_seconds,
                                                 "messages_per_second":total/elapsed,
                                                 "measurement":measurement,"results":rows})
            result["drained"] = snapshot(workers, server, address)
        result["status"] = "ok"
    except Exception as exc:
        result["status"] = "failed"; result["error"] = repr(exc)
    finally:
        if sampler:
            sampler.stop.set(); sampler.thread.join()
        for w in workers:
            try:
                w.close()
            except Exception as exc:
                result["status"] = "failed"; result["cleanup_error"] = repr(exc)
        if server:
            server.terminate()
            try:
                server.wait(timeout=5)
            except subprocess.TimeoutExpired:
                server.kill(); server.wait()
            log.close()
        (output / "result.json").write_text(json.dumps(result, indent=2) + "\n")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--server", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--repeats", type=int, default=3)
    parser.add_argument("--idle-seconds", type=float, default=5)
    parser.add_argument("--smoke", action="store_true", help="one agent, one repeat, no cross-process cases")
    args = parser.parse_args(); args.server = args.server.resolve(); args.output = args.output.resolve()
    if args.repeats < 1 or args.idle_seconds <= 0:
        parser.error("positive repeats and idle duration required")
    args.output.mkdir(parents=True, exist_ok=False)
    for binary in ("control", "worker", "demo"):
        subprocess.run(["go", "build", "-o", str(args.output / binary), "./cmd/"+binary], cwd=HERE, check=True)
    subprocess.run(["go", "build", "-tags", "embeddedonly", "-o", str(args.output / "worker-local"), "./cmd/worker"], cwd=HERE, check=True)
    versions = {"platform": platform.platform(), "machine": platform.machine(),
                "go": subprocess.check_output(["go", "version"], text=True).strip(),
                "valkey": subprocess.check_output([str(args.server), "--version"], text=True).strip(),
                "valkey_sha256": hashlib.sha256(args.server.read_bytes()).hexdigest(),
                "modules": subprocess.check_output(["go", "list", "-m", "all"], cwd=HERE, text=True).splitlines(),
                "idle_seconds":args.idle_seconds, "sample_seconds":.02,
                "server_persistence":"disabled: --save '' --appendonly no",
                "container_results":"not measured; native processes only"}
    versions["binary_sha256"] = {name: hashlib.sha256((args.output / name).read_bytes()).hexdigest()
                                 for name in ("control", "worker", "worker-local", "demo")}
    sources = sorted(p for p in HERE.rglob("*") if p.suffix in (".go", ".py"))
    sources += [ROOT / name for name in ("go.mod", "go.sum", "sdk/go.mod", "sdk/go.sum")]
    versions["source_sha256"] = {str(p.relative_to(ROOT)): hashlib.sha256(p.read_bytes()).hexdigest() for p in sources}
    (args.output / "metadata.json").write_text(json.dumps(versions, indent=2)+"\n")
    rows = []
    modes = ["baseline", "disabled", "embedded", "valkey-default", "valkey-tuned"]
    repeats = 1 if args.smoke else args.repeats
    for repeat in range(repeats):
        order = modes[repeat:] + modes[:repeat]
        if repeat % 2:
            order.reverse()
        for agents in ([1] if args.smoke else [1,8,32]):
            for mode in order:
                row=run_trial(args,mode,1,agents,repeat);rows.append(row)
                print(mode,1,agents,repeat,row["status"],row.get("error",""),flush=True)
        if not args.smoke:
            for processes in (2,8):
                for mode in (m for m in order if m.startswith("valkey")):
                    row=run_trial(args,mode,processes,4,repeat);rows.append(row)
                    print(mode,processes,4,repeat,row["status"],row.get("error",""),flush=True)
        (args.output / "results.json").write_text(json.dumps(rows,indent=2)+"\n")
    if any(row["status"]!="ok" for row in rows):
        raise SystemExit("failed trials recorded; do not interpret as passing measurements")


if __name__ == "__main__":
    main()
