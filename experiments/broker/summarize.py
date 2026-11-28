#!/usr/bin/env python3
"""Aggregate Phase 3A resource trials without treating summed RSS as per-client RSS."""
import argparse
from collections import defaultdict
import json
from pathlib import Path
from statistics import median


def distribution(values):
    return {"median": median(values), "min": min(values), "max": max(values)}


def summarize(trials):
    groups = defaultdict(list)
    for trial in trials:
        groups[trial["mode"], trial["processes"], trial["agents_per_process"]].append(trial)
    result = []
    for (mode, processes, agents), rows in sorted(groups.items()):
        client_ready, client_peak, client_cpu, aggregate = [], [], [], []
        service_ready, service_peak, valkey_ready, valkey_peak, rewrite_peak = [], [], [], [], []
        for row in rows:
            # The driver inserts client PIDs first, then service and Valkey PIDs.
            pids = list(row["initial_process_stats"])
            initial = row["initial_process_stats"]
            peak = row["samples"]["individual_peak_rss"]
            client_ready.append(max(initial[p]["rss"] for p in pids[:processes]))
            client_peak.append(max(peak[p] for p in pids[:processes]))
            client_cpu.append(max(row["idle_cpu_seconds"][p] for p in pids[:processes]))
            aggregate.append(row["samples"]["simultaneous_aggregate_peak_rss"])
            if mode == "remote":
                service, valkey = pids[processes:]
                service_ready.append(initial[service]["rss"])
                service_peak.append(peak[service])
                valkey_ready.append(initial[valkey]["rss"])
                valkey_peak.append(peak[valkey])
                rewrite_peak.append(row["samples"]["valkey_rewrite_children_peak_rss"])
        item = {"mode": mode, "processes": processes, "agents_per_process": agents, "trials": len(rows),
                "worst_client_ready_rss": distribution(client_ready),
                "worst_client_post_readiness_peak_rss": distribution(client_peak),
                "worst_client_idle_cpu_seconds": distribution(client_cpu),
                "deployment_post_readiness_peak_rss": distribution(aggregate),
                "observed_client_goroutines": sorted({v["Goroutines"] for row in rows for v in row["end_workers"]}),
                "observed_client_unix_connections": sorted({row[stage][pid]["unix_connections"]
                    for row in rows for stage in ["initial_process_stats", "final_process_stats"]
                    for pid in list(row["initial_process_stats"])[:processes]
                    if row[stage][pid]["unix_connections"] is not None}),
                "traffic": []}
        if all("startup_peak_rss" in row for row in rows):
            item["worst_client_startup_peak_rss"] = distribution([
                max(row["startup_peak_rss"].get(p, row["initial_process_stats"][p]["rss"])
                    for p in list(row["initial_process_stats"])[:processes]) for row in rows])
        for size in sorted({t["bytes"] for row in rows for t in row["traffic"]}):
            loads = [t for row in rows for t in row["traffic"] if t["bytes"] == size]
            item["traffic"].append({"body_bytes": size,
                                    "publications_per_second": distribution([t["messages_per_second"] for t in loads]),
                                    "worst_worker_backlog_burst_p95_us": distribution([t["maximum_worker_p95_us"] for t in loads])})
            retained = [t["shared_payloads"] for t in loads if t.get("shared_payloads")]
            if retained:
                item["traffic"][-1]["stored_publications"] = sorted({p["publications"] for p in retained})
                item["traffic"][-1]["encoded_body_bytes"] = sorted({p["encoded_body_bytes"] for p in retained})
                item["traffic"][-1]["shared_body_hash_bytes"] = distribution([p["hash_memory_bytes"] for p in retained])
        if rows[0].get("workload") == "sparse":
            item["sparse"] = {"publications_per_trial": 6, "body_bytes": 16384,
                "seconds": distribution([r["sparse"]["seconds"] for r in rows]),
                "maximum_delivery_us": distribution([max(i["maximum_delivery_us"] for i in r["sparse"]["iterations"]) for r in rows]),
                "maximum_publication_seconds": distribution([max(i["publication_seconds"] for i in r["sparse"]["iterations"]) for r in rows]),
                "deliveries_per_trial": sorted({sum(i["deliveries"] for i in r["sparse"]["iterations"]) for r in rows})}
        if mode == "remote":
            item.update({"service_ready_rss": distribution(service_ready), "service_post_readiness_peak_rss": distribution(service_peak),
                         "valkey_ready_rss": distribution(valkey_ready), "valkey_post_readiness_peak_rss": distribution(valkey_peak),
                         "sampled_rewrite_child_peak_rss": distribution(rewrite_peak),
                         "valkey_connections": sorted({r["valkey_connections"] for r in rows}),
                         "service_idle_cpu_seconds": distribution([r["idle_cpu_seconds"][list(r["initial_process_stats"])[processes]] for r in rows]),
                         "valkey_idle_cpu_seconds": distribution([r["idle_cpu_seconds"][list(r["initial_process_stats"])[processes + 1]] for r in rows]),
                         "all_clients_idle_cpu_seconds": distribution([sum(r["idle_cpu_seconds"][p] for p in list(r["initial_process_stats"])[:processes]) for r in rows]),
                         "completed_aof_rewrite_seconds": distribution([r["rewrite_seconds"] for r in rows]),
                         "aof_growth_bytes_before_rewrite": distribution([int(r["aof_after_traffic"]["aof_current_size"]) - int(r["aof_before"]["aof_current_size"]) for r in rows])})
            if rows[0].get("workload") == "channel":
                del item["aof_growth_bytes_before_rewrite"]
                item["aof_size_after_channel_workload_bytes"] = distribution([
                    int(r["aof_after_traffic"]["aof_current_size"]) for r in rows])
        result.append(item)
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    metadata = json.loads((args.directory / "metadata.json").read_text())
    summary = {"metadata": metadata, "groups": summarize(json.loads((args.directory / "results.json").read_text()))}
    if (args.directory / "heartbeat.json").exists():
        summary["heartbeat_12s"] = summarize(json.loads((args.directory / "heartbeat.json").read_text()))
    if (args.directory / "channels.json").exists():
        summary["channels"] = summarize(json.loads((args.directory / "channels.json").read_text()))
    if (args.directory / "sparse.json").exists():
        summary["sparse"] = summarize(json.loads((args.directory / "sparse.json").read_text()))
    output = json.dumps(summary, indent=2) + "\n"
    if args.output:
        args.output.write_text(output)
    else:
        print(output, end="")


if __name__ == "__main__":
    main()
