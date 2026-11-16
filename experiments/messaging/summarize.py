#!/usr/bin/env python3
"""Aggregate successful resource trials without hiding failed measurements."""
import argparse
import collections
import json
import re
from pathlib import Path
import statistics


def spread(values):
    return {"median": statistics.median(values), "min": min(values), "max": max(values)}


def calls(stats, command):
    value = stats.get("cmdstat_"+command, "calls=0")
    return int(value.split(",")[0].split("=")[1])


def summarize(root):
    rows = json.loads((root / "results.json").read_text())
    if any(row["status"] != "ok" for row in rows):
        raise ValueError("failed trials present; summary refused")
    groups = collections.defaultdict(list)
    for row in rows:
        groups[(row["mode"],row["processes"],row["agents_per_process"])].append(row)
    result = {"metadata":json.loads((root / "metadata.json").read_text()),"trial_count":len(rows),"groups":[]}
    for (mode,processes,agents),trials in sorted(groups.items()):
        group = {"mode":mode,"processes":processes,"agents_per_process":agents,"trials":len(trials)}
        for key in ("client_rss","server_rss","combined_rss","client_fds","client_threads"):
            group[key] = spread([row["initialized"][key] for row in trials])
        for key in ("goroutines","heap_bytes","runtime_bytes"):
            group[key] = spread([sum(w["stats"][key] for w in row["initialized"]["workers"]) for row in trials])
        for key in ("client_cpu_seconds","server_cpu_seconds"):
            group["idle_"+key] = spread([row["idle"][key] for row in trials])
        group["idle_xreadgroup_calls"] = spread([calls(row["idle_commands_after"],"xreadgroup")-calls(row["idle_commands_before"],"xreadgroup") for row in trials])
        if mode.startswith("valkey"):
            group["server_connections"] = spread([int(row["initialized"]["server_clients"]["connected_clients"])-1 for row in trials])
            group["server_used_memory"] = spread([int(row["initialized"]["server_memory"]["used_memory"]) for row in trials])
        workloads = collections.defaultdict(list)
        for trial in trials:
            for workload in trial.get("workloads",[]):
                workloads[(workload["kind"],workload["size"])].append(workload)
        group["workloads"] = []
        for (kind,size),cases in sorted(workloads.items()):
            case = {"kind":kind,"size":size,"count":cases[0]["count"]}
            for key in ("client_rss","server_rss","combined_rss"):
                case["sampled_peak_"+key] = spread([c["measurement"]["peak"][key] for c in cases])
            for key in ("client_cpu_seconds","server_cpu_seconds"):
                case[key] = spread([c["measurement"][key] for c in cases])
            if kind=="backlog":
                for key in ("client_rss","server_rss","combined_rss"):
                    case["backlog_"+key] = spread([c["backlog"][key] for c in cases])
            else:
                case["messages_per_second"] = spread([c["messages_per_second"] for c in cases])
                case["seconds"] = spread([c["seconds"] for c in cases])
                for p in ("p50","p95","p99"):
                    case["max_worker_"+p+"_ns"] = spread([max(r["latency_ns"][p] for r in c["results"]) for c in cases])
            group["workloads"].append(case)
        result["groups"].append(group)
    allocations = collections.defaultdict(list)
    allocation_path = root / "allocations.txt"
    if allocation_path.exists():
        for line in allocation_path.read_text().splitlines():
            match = re.match(r"BenchmarkQueue/([^/]+)/(\d+)-\d+\s+\d+\s+([\d.]+) ns/op\s+(\d+) B/op\s+(\d+) allocs/op", line)
            if match:
                mode,size,ns,bytes_,count = match.groups()
                allocations[(mode,int(size))].append((float(ns),int(bytes_),int(count)))
    result["depth_one_allocations"] = [{"mode":mode,"size":size,"bytes_per_cycle":spread([r[1] for r in samples]),
                                       "allocations_per_cycle":spread([r[2] for r in samples])}
                                      for (mode,size),samples in sorted(allocations.items())]
    return result


if __name__ == "__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory",type=Path)
    parser.add_argument("--output",type=Path,required=True)
    args=parser.parse_args()
    args.output.write_text(json.dumps(summarize(args.directory),indent=2)+"\n")
