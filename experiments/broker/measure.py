#!/usr/bin/env python3
"""Phase 3A local resource probe. Requires psutil; never calls an LLM.

Measurement sampling/readiness polling lives here, not in message consumers.
Inspired by Kaleado/nqueue and Kaleado/nchat; independent implementation.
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
import threading
import time

import psutil

ROOT = Path(__file__).resolve().parents[2]


def command(path, *args):
    with socket.socket(socket.AF_UNIX) as conn:
        conn.settimeout(5)
        conn.connect(str(path))
        conn.sendall((f"*{len(args)}\r\n" + "".join(
            f"${len(str(a).encode())}\r\n{a}\r\n" for a in args)).encode())
        stream = conn.makefile("rb")
        return read_response(stream)


def read_response(stream):
    line = stream.readline()
    if line.startswith(b"+"):
        return line[1:-2].decode()
    if line.startswith(b":"):
        return int(line[1:])
    if line.startswith(b"*"):
        return [read_response(stream) for _ in range(int(line[1:]))]
    if line.startswith(b"$"):
        size = int(line[1:])
        if size == -1:
            return None
        data = stream.read(size)
        if stream.read(2) != b"\r\n":
            raise RuntimeError("incomplete Valkey response")
        return data.decode()
    raise RuntimeError(repr(line))


def info(path, section):
    return dict(line.split(":", 1) for line in command(path, "INFO", section).splitlines()
                if ":" in line and not line.startswith("#"))


def stats(pid):
    p = psutil.Process(pid)
    cpu = p.cpu_times()
    result = {"rss": p.memory_info().rss, "cpu": cpu.user + cpu.system,
              "fds": p.num_fds(), "threads": p.num_threads()}
    try:
        result["io"] = p.io_counters()._asdict()
    except (AttributeError, psutil.AccessDenied, NotImplementedError):
        result["io"] = None
    try:
        result["unix_connections"] = len(p.net_connections(kind="unix"))
    except (AttributeError, psutil.AccessDenied, NotImplementedError, ValueError):
        result["unix_connections"] = None
    return result


class StartupSamples:
    """Observe construction separately, including the service's Valkey child."""
    def __init__(self):
        self.roots = []
        self.lock = threading.Lock()
        self.peaks = {}
        self.stop = threading.Event()
        self.error = None
        self.thread = threading.Thread(target=self.loop)
        self.thread.start()

    def add(self, pid, service=False):
        with self.lock:
            self.roots.append((pid, service))

    def sample(self):
        with self.lock:
            roots = list(self.roots)
        for pid, service in roots:
            try:
                parent = psutil.Process(pid)
                processes = [parent] + (parent.children(recursive=True) if service else [])
                for process in processes:
                    rss = process.memory_info().rss
                    key = str(process.pid)
                    self.peaks[key] = max(self.peaks.get(key, 0), rss)
            except psutil.NoSuchProcess:
                pass

    def loop(self):
        try:
            while not self.stop.wait(.02):
                self.sample()
        except Exception as exc:
            self.error = exc

    def finish(self):
        self.stop.set()
        self.thread.join()
        self.sample()
        if self.error:
            raise self.error
        return self.peaks


class Samples:
    def __init__(self, clients, service, valkey):
        self.pids = clients + ([service, valkey] if service else [])
        self.clients, self.service, self.valkey = clients, service, valkey
        self.peaks = {str(p): 0 for p in self.pids}
        self.aggregate_peak = self.rewrite_children_peak = 0
        self.stop = threading.Event()
        self.error = None
        self.first = self.sample()
        self.thread = threading.Thread(target=self.loop)
        self.thread.start()

    def sample(self):
        # Keep the 20ms loop limited to RSS/CPU; connection enumeration is outside it.
        current = {}
        for pid in self.pids:
            p = psutil.Process(pid)
            cpu = p.cpu_times()
            current[str(pid)] = {"rss": p.memory_info().rss, "cpu": cpu.user + cpu.system}
            self.peaks[str(pid)] = max(self.peaks[str(pid)], current[str(pid)]["rss"])
        children_rss = 0
        if self.valkey:
            for child in psutil.Process(self.valkey).children():
                try:
                    children_rss += child.memory_info().rss
                except psutil.NoSuchProcess:
                    pass
        self.rewrite_children_peak = max(self.rewrite_children_peak, children_rss)
        self.aggregate_peak = max(self.aggregate_peak, sum(v["rss"] for v in current.values()) + children_rss)
        return current

    def loop(self):
        try:
            while not self.stop.wait(.02):
                self.sample()
        except Exception as exc:
            self.error = exc
            self.stop.set()

    def finish(self):
        self.stop.set()
        self.thread.join()
        if self.error:
            raise self.error
        last = self.sample()
        return {"first": self.first, "last": last, "individual_peak_rss": self.peaks,
                "simultaneous_aggregate_peak_rss": self.aggregate_peak,
                "valkey_rewrite_children_peak_rss": self.rewrite_children_peak}


def send(proc, value):
    proc.stdin.write(json.dumps(value) + "\n")
    proc.stdin.flush()


def receive(proc):
    line = proc.stdout.readline()
    if not line:
        raise RuntimeError(f"worker exited: {proc.poll()}")
    value = json.loads(line)
    if value.get("Error"):
        raise RuntimeError(value["Error"])
    return value


def stop(proc):
    if proc is None:
        return
    if proc.poll() is None:
        proc.terminate()
    try:
        proc.wait(timeout=12)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.wait()


def rewrite(path):
    before = info(path, "persistence")
    started = time.monotonic()
    command(path, "BGREWRITEAOF")
    deadline = started + 30
    while True:
        after = info(path, "persistence")
        if after["aof_rewrite_in_progress"] == "0" and int(after["aof_rewrites"]) > int(before["aof_rewrites"]):
            break
        if time.monotonic() >= deadline:
            raise RuntimeError("AOF rewrite timeout")
        time.sleep(.02)
    if after["aof_last_bgrewrite_status"] != "ok":
        raise RuntimeError("AOF rewrite failed")
    return {"seconds": time.monotonic() - started, "persistence": after}


def payloads(path):
    values = command(path, "EVAL", "local v=redis.call('HVALS',KEYS[1]);local n=0;for _,s in ipairs(v) do n=n+string.len(s) end;return {#v,n}", 1, "zlc-broker:{demo}:bodies")
    return {"publications": values[0], "encoded_body_bytes": values[1],
            "hash_memory_bytes": command(path, "MEMORY", "USAGE", "zlc-broker:{demo}:bodies")}


def broadcast(workers, ready, channel, size, count, valkey_socket=None):
    started = time.monotonic()
    send(workers[0], {"Kind": "publish", "Channel": channel, "Bytes": size, "Count": count})
    publication = receive(workers[0])
    for p in workers:
        send(p, {"Kind": "peek"})
    for p in workers:
        receive(p)
    retained = payloads(valkey_socket) if valkey_socket else None
    if retained and retained["publications"] != count:
        raise RuntimeError("broadcast did not share one body per publication")
    overlap = rewrite(valkey_socket) if valkey_socket else None
    for p in workers:
        send(p, {"Kind": "drain", "Channel": channel, "From": ready[0]["Sender"], "Bytes": size, "Count": count})
    replies = [receive(p) for p in workers]
    expected = count * sum(len(r["AgentIDs"]) for r in ready)
    if sum(r["Deliveries"] for r in replies) != expected:
        raise RuntimeError("incomplete fanout drain")
    if valkey_socket and payloads(valkey_socket)["publications"] != 0:
        raise RuntimeError("body references leaked after successful consumption")
    elapsed = time.monotonic() - started
    return {"bytes": size, "publications": count, "deliveries": expected, "seconds": elapsed,
            "messages_per_second": count / elapsed, "maximum_worker_p95_us": max(r["P95Micros"] for r in replies),
            "publication_seconds": publication["Seconds"], "shared_payloads": retained,
            "rewrite_with_backlog": overlap, "workers": replies}


def sparse(workers, ready, channel):
    began = time.monotonic()
    iterations = []
    for i in range(6):
        time.sleep(max(0, began + i * 5 - time.monotonic()))
        send(workers[0], {"Kind": "publish", "Channel": channel, "Bytes": 16384, "Count": 1})
        publication = receive(workers[0])
        for p in workers:
            send(p, {"Kind": "drain", "Channel": channel, "From": ready[0]["Sender"], "Bytes": 16384, "Count": 1})
        replies = [receive(p) for p in workers]
        expected = sum(len(r["AgentIDs"]) for r in ready)
        if sum(r["Deliveries"] for r in replies) != expected:
            raise RuntimeError("incomplete sparse fanout")
        iterations.append({"publication_seconds": publication["Seconds"], "maximum_delivery_us": max(r["MaxMicros"] for r in replies), "deliveries": expected})
    time.sleep(max(0, began + 30 - time.monotonic()))
    return {"seconds": time.monotonic() - began, "iterations": iterations}


def trial(args, service_bin, worker_bin, mode, processes, agents, workload_kind="direct"):
    with tempfile.TemporaryDirectory(prefix="zb-eval-", dir="/tmp") as temporary:
        base = Path(temporary)
        service = None
        workers = []
        sampler = None
        startup = StartupSamples()
        try:
            broker = base / "broker.sock"
            valkey_socket = base / "data" / "v.sock"
            if mode == "remote":
                service = subprocess.Popen([str(service_bin), "-socket", str(broker), "-data", str(base / "data"),
                                            "-valkey", args.valkey], stdout=subprocess.PIPE, text=True)
                startup.add(service.pid, service=True)
                ready = service.stdout.readline()
                if not ready.startswith("zlc-broker ready:"):
                    raise RuntimeError("service did not start")
            ready_workers = []
            for _ in range(processes):
                p = subprocess.Popen([str(worker_bin), "-mode", mode, "-agents", str(agents), "-socket", str(broker)],
                                     stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
                workers.append(p)
                startup.add(p.pid)
                ready_workers.append(receive(p))
            channel = None
            if workload_kind != "direct":
                send(workers[0], {"Kind": "create_channel", "Name": "benchmark"})
                created = receive(workers[0])["Channel"]
                for p in workers:
                    send(p, {"Kind": "subscribe", "Name": "benchmark"})
                channels = [receive(p)["Channel"] for p in workers]
                if any(channel != created for channel in channels):
                    raise RuntimeError("subscriber joined an unexpected channel")
                channel = channels[0]
            startup_peaks = startup.finish()
            startup = None
            valkey_pid = int(info(valkey_socket, "server")["process_id"]) if service else None
            initial = {str(p.pid): stats(p.pid) for p in workers}
            if service:
                initial[str(service.pid)] = stats(service.pid)
                initial[str(valkey_pid)] = stats(valkey_pid)
            sampler = Samples([p.pid for p in workers], service.pid if service else None, valkey_pid)
            idle_start = sampler.sample()
            time.sleep(args.idle_seconds)
            idle_end = sampler.sample()
            idle_cpu = {p: idle_end[p]["cpu"] - idle_start[p]["cpu"] for p in idle_start}
            connections = int(info(valkey_socket, "clients")["connected_clients"]) - 1 if service else 0
            workload = []
            before_aof = info(valkey_socket, "persistence") if service else {}
            sparse_result = None
            if workload_kind == "sparse":
                sparse_result = sparse(workers, ready_workers, channel)
            elif workload_kind == "channel":
                for size in [1024, 16384]:
                    workload.append(broadcast(workers, ready_workers, channel, size, 32, valkey_socket if service else None))
            elif mode != "disabled":
                for size in [1024, 16384]:
                    started = time.monotonic()
                    for i, p in enumerate(workers):
                        peer = ready_workers[(i + 1) % processes] if mode == "remote" else ready_workers[i]
                        origin = ready_workers[(i - 1) % processes] if mode == "remote" else ready_workers[i]
                        send(p, {"Kind": "traffic", "AgentIDs": peer["AgentIDs"], "From": origin["Sender"], "Bytes": size, "Count": 128})
                    replies = [receive(p) for p in workers]
                    seconds = time.monotonic() - started
                    workload.append({"bytes": size, "publications": 128 * processes, "seconds": seconds,
                                     "messages_per_second": 128 * processes / seconds,
                                     "maximum_worker_p95_us": max(r["P95Micros"] for r in replies), "workers": replies})
            rewrite_seconds = None
            after_rewrite = {}
            after_aof = info(valkey_socket, "persistence") if service else {}
            if service:
                final_rewrite = rewrite(valkey_socket)
                rewrite_seconds = final_rewrite["seconds"]
                after_rewrite = final_rewrite["persistence"]
            sample_result = sampler.finish()
            sampler = None
            for p in workers:
                send(p, {"Kind": "stats"})
            end_workers = [receive(p) for p in workers]
            final_stats = {pid: stats(int(pid)) for pid in sample_result["individual_peak_rss"]}
            return {"mode": mode, "workload": workload_kind, "processes": processes, "agents_per_process": agents,
                    "client_pids": [p.pid for p in workers], "service_pid": service.pid if service else None, "valkey_pid": valkey_pid,
                    "startup_peak_rss": startup_peaks, "sparse": sparse_result,
                    "initial_process_stats": initial, "ready": ready_workers, "end_workers": end_workers,
                    "final_process_stats": final_stats,
                    "idle_cpu_seconds": idle_cpu, "valkey_connections": connections,
                    "traffic": workload, "aof_before": before_aof, "aof_after_traffic": after_aof,
                    "aof_after_rewrite": after_rewrite,
                    "rewrite_seconds": rewrite_seconds, "samples": sample_result}
        finally:
            if startup:
                startup.finish()
            if sampler:
                sampler.finish()
            # EOF lets probe Close join its service cleanup before terminating it.
            for p in workers:
                if p.poll() is None:
                    p.stdin.close()
                    try:
                        p.wait(timeout=8)
                    except subprocess.TimeoutExpired:
                        stop(p)
            stop(service)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--valkey", required=True)
    parser.add_argument("--output", required=True)
    parser.add_argument("--repeats", type=int, default=3)
    parser.add_argument("--idle-seconds", type=float, default=2)
    parser.add_argument("--heartbeat-idle-seconds", type=float, default=12)
    parser.add_argument("--smoke", action="store_true")
    args = parser.parse_args()
    output = Path(args.output).resolve()
    output.mkdir(parents=True, exist_ok=False)
    service, worker = output / "zlc-broker", output / "client"
    subprocess.run(["go", "build", "-o", str(service), "./code/broker/cli"], cwd=ROOT, check=True)
    subprocess.run(["go", "build", "-o", str(worker), "./experiments/broker/client"], cwd=ROOT, check=True)
    metadata = {"platform": platform.platform(), "go": subprocess.check_output(["go", "version"], text=True).strip(),
                "valkey": subprocess.check_output([args.valkey, "--version"], text=True).strip(),
                "hashes": {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in [service, worker]},
                "idle_seconds": args.idle_seconds, "repeats": args.repeats,
                "heartbeat_idle_seconds": args.heartbeat_idle_seconds,
                "limitations": ["20ms sampling can miss brief peaks", "startup and post-readiness sampling are separate; very short peaks may be missed", "sum RSS double-counts shared pages",
                                "all probe modes link the remote client", "traffic uses raw inboxes beside idle SDK sessions; not the integrated resource gate",
                                "OS disk IO/Unix connection counters may be unavailable; AOF sizes are not disk-write counts"]}
    (output / "metadata.json").write_text(json.dumps(metadata, indent=2))
    topologies = [(1, 1)] if args.smoke else [(1, 1), (1, 8), (1, 32), (2, 4), (8, 4)]
    cases = [(m, p, a) for p, a in topologies for m in ["disabled", "embedded", "remote"]]
    results = []
    for repeat in range(args.repeats):
        ordered = cases[repeat % len(cases):] + cases[:repeat % len(cases)]
        if repeat % 2:
            ordered.reverse()
        for mode, processes, agents in ordered:
            print(f"{repeat + 1}: {mode} {processes}x{agents}", flush=True)
            result = trial(args, service, worker, mode, processes, agents)
            result["repeat"] = repeat
            results.append(result)
            (output / "results.json").write_text(json.dumps(results, indent=2))
    channel_cases = [("embedded", 1, a) for a in ([1] if args.smoke else [1, 8, 32])]
    channel_cases += [("remote", p, a) for p, a in topologies]
    channel_rows = []
    for repeat in range(args.repeats):
        for mode, processes, agents in channel_cases:
            print(f"Channels {repeat + 1}: {mode} {processes}x{agents}", flush=True)
            result = trial(args, service, worker, mode, processes, agents, "channel")
            result["repeat"] = repeat
            channel_rows.append(result)
            (output / "channels.json").write_text(json.dumps(channel_rows, indent=2))
    if not args.smoke:
        sparse_rows = []
        for repeat in range(args.repeats):
            print(f"Sparse broadcasts: {repeat + 1}", flush=True)
            result = trial(args, service, worker, "remote", 8, 4, "sparse")
            result["repeat"] = repeat
            sparse_rows.append(result)
            (output / "sparse.json").write_text(json.dumps(sparse_rows, indent=2))
    if not args.smoke:
        heartbeat_rows = []
        args.idle_seconds = args.heartbeat_idle_seconds
        for repeat in range(args.repeats):
            print(f"Heartbeat idle window: {repeat + 1}", flush=True)
            result = trial(args, service, worker, "remote", 8, 4)
            result["repeat"] = repeat
            result["idle_seconds"] = args.idle_seconds
            heartbeat_rows.append(result)
            (output / "heartbeat.json").write_text(json.dumps(heartbeat_rows, indent=2))
    print(output / "results.json")


if __name__ == "__main__":
    main()
