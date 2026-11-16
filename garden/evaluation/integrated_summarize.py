#!/usr/bin/env python3
"""Summarize complete Phase 4 trials using the worst individual client."""
import argparse
from collections import defaultdict
import json
from pathlib import Path
from statistics import median


def case_key(case):
    return json.dumps(case, sort_keys=True, separators=(",", ":"))


def distribution(values):
    return {"min": min(values), "median": median(values), "max": max(values)}


def summarize(rows, expected_cases, repeats):
    expected = {(case_key(case), repeat) for case in expected_cases
                for repeat in range(repeats)}
    seen, errors, groups = set(), [], defaultdict(list)
    maximum = 0
    for index, row in enumerate(rows):
        prior_errors = len(errors)
        label = f"trial {index}"
        key = (case_key(row.get("case", {})), row.get("repeat"))
        if key not in expected:
            errors.append(f"{label}: unexpected case/repetition")
        if key in seen:
            errors.append(f"{label}: duplicate case/repetition")
        seen.add(key)
        if row.get("error") or row.get("fixture", {}).get("errors"):
            errors.append(f"{label}: workload or fixture failure")
        if "errors" not in row.get("fixture", {}):
            errors.append(f"{label}: missing verified fixture report")
        clients, closed = row.get("client_pids", []), row.get("closed", [])
        if len(clients) != row.get("case", {}).get("processes") or len(closed) != len(clients):
            errors.append(f"{label}: incomplete client reports")
        if len(set(clients)) != len(clients):
            errors.append(f"{label}: duplicate client identities")
        required_phases = {"startup", "idle", "active", "retained", "shutdown"}
        if not required_phases.issubset(row.get("phases", {})):
            errors.append(f"{label}: incomplete measurement phases")
        peaks = []
        for client, report in zip(clients, closed):
            hwm = report.get("stats", {}).get("high_water_rss")
            if not isinstance(hwm, int) or hwm <= 0:
                errors.append(f"{label}: missing client high-water RSS")
                hwm = 0
            exit_hwm = report.get("stats", {}).get("exit_high_water_rss")
            if not isinstance(exit_hwm, int) or exit_hwm <= 0:
                errors.append(f"{label}: missing client exit high-water RSS")
                exit_hwm = 0
            observations = [exit_hwm]
            if not row.get("phases"):
                errors.append(f"{label}: missing phase samples")
            for name, phase in row.get("phases", {}).items():
                value = phase.get("peak_rss", {}).get(str(client))
                if not isinstance(value, int) or value <= 0:
                    errors.append(f"{label}: missing {name} RSS for client {client}")
                else:
                    observations.append(value)
            peaks.append(max([hwm] + observations))
        peak = max(peaks, default=0)
        if len(errors) == prior_errors:
            maximum = max(maximum, peak)
            groups[key[0]].append((row, peak))
    if expected - seen:
        errors.append(f"missing {len(expected - seen)} case/repetition results")
    summaries = []
    for key, items in sorted(groups.items()):
        summary = {"case": json.loads(key), "trials": len(items),
                   "worst_client_peak_rss": distribution([peak for _, peak in items]),
                   "phases": {}}
        names = sorted({name for row, _ in items for name in row.get("phases", {})})
        for name in names:
            phases = [(row, row["phases"][name]) for row, _ in items if name in row.get("phases", {})]
            values = [max((phase.get("peak_rss", {}).get(str(pid), 0) for pid in row.get("client_pids", [])), default=0)
                      for row, phase in phases]
            stage = {"worst_sampled_client_rss": distribution(values)}
            for field in ["simultaneous_runtime_peak_rss", "simultaneous_with_fixture_peak_rss",
                          "rewrite_children_peak_rss", "container_current_peak_bytes", "seconds"]:
                available = [phase[field] for _, phase in phases if phase.get(field) is not None]
                if available:
                    stage[field] = distribution(available)
            launchers = [phase["launcher_peak_rss"] for _, phase in phases if "launcher_peak_rss" in phase]
            if launchers:
                stage["launcher_peak_rss"] = distribution(launchers)
            for role in ["fixture", "service", "valkey"]:
                available = [phase.get("peak_rss", {}).get(str(row.get(role + "_pid"))) for row, phase in phases]
                available = [v for v in available if v is not None]
                if available:
                    stage[role + "_sampled_peak_rss"] = distribution(available)
                cpu = [phase["last"][str(row[role + "_pid"])]["cpu"] - phase["first"][str(row[role + "_pid"])]["cpu"]
                       for row, phase in phases if str(row.get(role + "_pid")) in phase.get("first", {})
                       and str(row.get(role + "_pid")) in phase.get("last", {})]
                if cpu:
                    stage[role + "_cpu_seconds"] = distribution(cpu)
            cpu = [sum(phase["last"][str(pid)]["cpu"] - phase["first"][str(pid)]["cpu"]
                       for pid in row["client_pids"])
                   for row, phase in phases if all(str(pid) in phase.get("first", {})
                                                   and str(pid) in phase.get("last", {}) for pid in row["client_pids"])]
            stage["all_clients_cpu_seconds"] = distribution(cpu) if cpu else None
            summary["phases"][name] = stage
        for field, label in [("total_alloc", "allocation_bytes"), ("mallocs", "allocations")]:
            values = [max(last["stats"][field] - first["stats"][field]
                          for first, last in zip(row["idle_workers"]["after"], row["retained_workers"]))
                      for row, _ in items if row.get("idle_workers") and row.get("retained_workers")]
            if values:
                summary["worst_client_active_" + label] = distribution(values)
        goroutines = [max(report["stats"]["goroutines"] for stage in [row.get("ready", []), row.get("retained_workers", []), row.get("closed", [])]
                          for report in stage) for row, _ in items if row.get("ready")]
        if goroutines:
            summary["worst_observed_client_goroutines"] = distribution(goroutines)
        for field in ["unix_connections", "tcp_connections", "fds"]:
            values = [row[stage][str(pid)][field] for row, _ in items
                      for stage in ["initial_process_stats", "final_process_stats"] if row.get(stage)
                      for pid in row["client_pids"] if row[stage][str(pid)].get(field) is not None]
            if values:
                summary["observed_client_" + field] = sorted(set(values))
        publication_latencies = [publication["admitted_ns"] - publication["sent_ns"]
                                 for row, _ in items for publication in row.get("publications", [])]
        if publication_latencies:
            summary["publications"] = len(publication_latencies)
            summary["publication_max_ms"] = max(publication_latencies) / 1e6
        latencies = [obs["seen_ns"] - obs["sent_ns"] for row, _ in items
                     for obs in row.get("fixture", {}).get("observations", [])]
        if latencies:
            summary["delivery_observations"] = len(latencies)
            summary["delivery_max_ms"] = max(latencies) / 1e6
        summaries.append(summary)
    return {"valid": not errors, "errors": errors,
            "trials": len(rows), "expected_trials": len(expected),
            "maximum_client_peak_rss": maximum,
            "groups": summaries}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    metadata = json.loads((args.directory / "metadata.json").read_text())
    rows = [json.loads(path.read_text()) for path in sorted(args.directory.glob("trial-*/result.json"))]
    result = summarize(rows,
                       metadata["cases"], metadata["repeats"])
    result["metadata"] = metadata
    text = json.dumps(result, indent=2) + "\n"
    if args.output:
        args.output.write_text(text)
    else:
        print(text, end="")
    if not result["valid"]:
        raise SystemExit(1)


if __name__ == "__main__":
    main()
