"""Validation and unit-labelled summaries for the permanent resource suite."""
import math
import statistics

BUDGET_BYTES = 32_000_000


def number(value, name, positive=False):
    if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value):
        raise ValueError(f"invalid {name}: {value!r}")
    if value < 0 or (positive and value == 0):
        raise ValueError(f"invalid {name}: {value!r}")
    return value


def counter_delta(before, after, name):
    """Missing/unsupported counters stay null; resets invalidate the measurement."""
    if before is None or after is None:
        return None
    number(before, name)
    number(after, name)
    if after < before:
        raise ValueError(f"counter {name} decreased")
    return after - before


def process_delta(before, after, seconds):
    if before["pid"] != after["pid"] or before["created"] != after["created"]:
        raise ValueError("process identity changed between checkpoints")
    number(seconds, "wall_seconds", positive=True)
    cpu = counter_delta(before.get("cpu_seconds"), after.get("cpu_seconds"), "cpu_seconds")
    fields = ["read_count", "write_count", "read_bytes", "write_bytes"]
    first, last = before.get("io") or {}, after.get("io") or {}
    return {"cpu_seconds": cpu, "cpu_percent_one_core": None if cpu is None else 100 * cpu / seconds,
            "io": {field: counter_delta(first.get(field), last.get(field), field) for field in fields}}


def validate_workload(case, reply, fixture=None, rounds=None):
    """Check logical counters independently of the workload's own acceptance flag."""
    ledger = reply["ledger"]
    for name, value in ledger.items():
        number(value, f"ledger.{name}")
    rounds = case["rounds"] if rounds is None else rounds
    expected = case["active"] * rounds
    for name, value in {"rounds": expected, "tool_calls": expected,
                        "tool_text_bytes": expected * case["tool_bytes"],
                        "replay_blob_bytes": expected * case["replay_bytes"]}.items():
        if ledger.get(name) != value:
            raise ValueError(f"{name}: expected {value}, got {ledger.get(name)}")
    expected_checks = expected * 2 if case.get("compaction") else 0
    if ledger.get("context_checks", 0) != expected_checks:
        raise ValueError("unexpected context-management callback count")
    messaging = case["scenario"] in ["burst", "fanout", "targeted"]
    if not messaging and ledger.get("model_calls") != expected * 2:
        raise ValueError("unexpected worker model call count")
    if case.get("file_tool"):
        if ledger.get("file_reads") != expected or ledger.get("file_read_bytes") != expected * case["tool_bytes"]:
            raise ValueError("file tool I/O count mismatch")
    if case["provider"] == "fake":
        if fixture is not None:
            raise ValueError("fake workload unexpectedly used HTTP fixture")
        for group in ["provider", "control"]:
            if any(reply["stats"]["http"][group].get(field) != 0 for field in
                   ["requests", "request_bytes", "response_bytes", "failures"]):
                raise ValueError("fake workload unexpectedly performed HTTP I/O")
        return
    if fixture is None or fixture.get("errors"):
        raise ValueError("missing or failing native fixture")
    if fixture["models"] != case["agents"] or fixture["tool_calls"] != expected:
        raise ValueError("fixture model/tool count mismatch")
    if not messaging and fixture["completions"] != expected:
        raise ValueError("fixture completion count mismatch")
    if fixture["requests"] != fixture["tool_calls"] + fixture["completions"]:
        raise ValueError("fixture generation count mismatch")
    if ledger["model_calls"] != fixture["requests"]:
        raise ValueError("worker/fixture request disagreement")
    traffic = fixture["traffic"]["provider"]
    if traffic["requests"] != fixture["requests"] or traffic["failures"] != 0:
        raise ValueError("provider traffic count mismatch (control traffic cannot satisfy generation counts)")
    client = reply["stats"]["http"]["provider"]
    for field in ["requests", "request_bytes", "response_bytes", "failures"]:
        if client[field] != traffic[field]:
            raise ValueError("worker/fixture HTTP counter disagreement: " + field)
    for field in ["request_bytes", "response_bytes"]:
        number(traffic[field], "provider." + field, positive=bool(expected))


def publication_ledger(publications):
    ids = set()
    unique, recipients = 0, 0
    for publication in publications:
        if publication["id"] in ids:
            raise ValueError("duplicate published message ID")
        ids.add(publication["id"])
        size = number(publication["bytes"], "publication.bytes", positive=True)
        count = number(publication["recipients"], "publication.recipients", positive=True)
        unique += size
        recipients += size * count
    return {"publication_body_bytes": unique, "recipient_body_bytes": recipients}


def validate_model_activity(case, fixture, models):
    counts = fixture["model_requests"]
    if set(counts) - set(models):
        raise ValueError("unknown model received generation request")
    if case["scenario"] == "targeted":
        expected = {model: 0 for model in models}
        for observation in fixture["observations"]:
            expected[observation["model"]] += 1
    elif case["scenario"] in ["history", "growth", "idle"]:
        expected = {model: case["rounds"] * 2 if index < case["active"] else 0
                    for index, model in enumerate(models)}
    else:
        expected = {model: 0 for model in models[case["active"]:]} if case["scenario"] == "burst" else {}
    for model, count in expected.items():
        if counts.get(model, 0) != count:
            raise ValueError(f"unexpected request count for {model}: {counts.get(model, 0)} != {count}")


def phase_metrics(row):
    result = {}
    identities = row["pids"]
    for name, phase in row["phases"].items():
        seconds = number(phase["seconds"], "phase.seconds", positive=True)
        roles = {}
        for role, identity in identities.items():
            pid = str(identity["pid"])
            first, last = phase["first"].get(pid), phase["last"].get(pid)
            peak = phase["peak_rss"].get(pid)
            if peak is not None:
                number(peak, role + ".sampled_peak_rss_bytes", positive=True)
            cpu = counter_delta(first.get("cpu"), last.get("cpu"), role + ".cpu") if first and last else None
            roles[role] = {"sampled_peak_rss_bytes": peak, "cpu_seconds": cpu,
                           "cpu_percent_one_core": None if cpu is None else cpu / seconds * 100}
        result[name] = {"wall_seconds": seconds, "roles": roles,
                        "simultaneous_runtime_peak_rss_bytes": phase["simultaneous_runtime_peak_rss"]}
    return result


def validate_trial(row):
    if row.get("valid") is not True or row.get("error") or row.get("cleanup_errors"):
        raise ValueError(row.get("error") or "invalid or incomplete trial")
    for required in ["case", "repeat", "variant", "diagnostics", "pids", "phases", "checkpoints"]:
        if required not in row:
            raise ValueError(f"missing trial field {required}")
    if not row["phases"]:
        raise ValueError("missing phase samples")
    for role, identity in row["pids"].items():
        number(identity["pid"], role + ".pid", positive=True)
        number(identity["created"], role + ".created", positive=True)
    phase_metrics(row)
    if "client" in row["pids"]:
        pid = str(row["pids"]["client"]["pid"])
        peaks = [p["peak_rss"][pid] for p in row["phases"].values() if pid in p["peak_rss"]]
        if not peaks:
            raise ValueError("no sampled client RSS")
        hwm = row.get("client_exit_high_water_rss_bytes")
        if hwm is None and not row.get("high_water_rss_unsupported_reason"):
            raise ValueError("missing supported client high-water RSS")
        if hwm is not None:
            number(hwm, "client_exit_high_water_rss_bytes", positive=True)
    if row["case"]["scenario"] == "queue":
        if row["queue"]["valid"] is not True:
            raise ValueError("invalid queue control")
        return
    for checkpoint in ["ready", "retained", "released"]:
        if checkpoint not in row["checkpoints"]:
            raise ValueError("missing checkpoint " + checkpoint)
    for checkpoint in row["checkpoints"].values():
        worker = checkpoint["worker"]
        for field in ["heap_alloc", "heap_inuse", "heap_sys", "total_alloc", "mallocs", "num_gc", "goroutines"]:
            number(worker["stats"][field], "worker." + field)
        for role, sample in checkpoint["processes"].items():
            identity = row["pids"][role]
            if sample["pid"] != identity["pid"] or sample["created"] != identity["created"]:
                raise ValueError("PID reuse changed process identity")
            number(sample["rss_bytes"], role + ".rss_bytes", positive=True)
    retained = row["checkpoints"]["retained"]
    validate_workload(row["case"], retained["worker"], row.get("fixture"))
    deliveries = publication_ledger(row.get("publications", []))
    if retained["worker"]["ledger"].get("delivered_body_bytes", 0) != deliveries["recipient_body_bytes"]:
        raise ValueError("recipient body bytes disagree with worker delivery ledger")
    if row.get("publication_ledger", deliveries) != deliveries:
        raise ValueError("publication ledger disagreement")
    if row["case"]["provider"] != "fake":
        validate_model_activity(row["case"], row["fixture"], row["ready"]["models"])


def trial_metrics(row):
    validate_trial(row)
    phases = phase_metrics(row)
    peaks = [p["roles"]["client"]["sampled_peak_rss_bytes"] for p in phases.values()
             if "client" in p["roles"] and p["roles"]["client"]["sampled_peak_rss_bytes"] is not None]
    sampled = max(peaks) if peaks else None
    hwm = row.get("client_exit_high_water_rss_bytes")
    peak = max(v for v in [sampled, hwm] if v is not None) if sampled is not None or hwm is not None else None
    retained = row["checkpoints"].get("retained", {}).get("worker", {})
    initial_stats = row["checkpoints"].get("ready", {}).get("worker", {}).get("stats", {})
    retained_stats = retained.get("stats", {})
    counters = {field: counter_delta(initial_stats.get(field), retained_stats.get(field), field)
                for field in ["total_alloc", "mallocs", "num_gc", "pause_total_ns"]}
    return {"case": row["case"]["name"], "variant": row["variant"], "repeat": row["repeat"],
            "sampled_client_peak_rss_bytes": sampled, "client_exit_high_water_rss_bytes": hwm,
            "client_peak_rss_bytes": peak, "over_32mb_budget": None if peak is None else peak > BUDGET_BYTES,
            "retained_heap_alloc_bytes": retained.get("stats", {}).get("heap_alloc"),
            "publication_ledger": row.get("publication_ledger"),
            "logical_ledger": retained.get("ledger"), "go_retained": retained_stats or None,
            "go_counter_deltas": counters, "phases": phases,
            "provider_traffic": row.get("fixture", {}).get("traffic"),
            "valkey": row.get("valkey_delta"), "process_totals": row.get("process_totals"),
            "transcript_bytes": row.get("transcript_bytes"), "proxy": row.get("proxy")}


def summarize(rows, planned):
    expected = {(r["case"]["name"], r["repeat"], r["variant"], r["diagnostics"]) for r in planned}
    seen, errors, trials = set(), [], []
    for row in rows:
        key = row["case"]["name"], row["repeat"], row["variant"], row["diagnostics"]
        if key in seen:
            errors.append(f"duplicate trial {key}")
        seen.add(key)
        try:
            metrics = trial_metrics(row)
            if not row["diagnostics"]:
                trials.append(metrics)
        except (ValueError, KeyError, TypeError) as exc:
            errors.append(f"{key}: {exc}")
    if seen != expected:
        errors.append(f"trial set mismatch: missing {expected-seen}, unexpected {seen-expected}")
    groups = []
    for name, variant in sorted({(r["case"], r["variant"]) for r in trials}):
        samples = [r for r in trials if (r["case"], r["variant"]) == (name, variant)]
        peaks = [r["client_peak_rss_bytes"] for r in samples if r["client_peak_rss_bytes"] is not None]
        groups.append({"case": name, "variant": variant, "samples": len(samples),
                       "client_peak_rss_bytes": None if not peaks else {
                           "minimum": min(peaks), "median": statistics.median(peaks), "maximum": max(peaks)},
                       "budget_exceedances": sum(r["over_32mb_budget"] is True for r in samples)})
    return {"schema_version": 1, "valid": not errors, "budget_bytes": BUDGET_BYTES,
            "errors": errors, "groups": groups, "trials": trials,
            "diagnostic_trials": sum(bool(r["diagnostics"]) for r in rows)}


def markdown(report):
    lines = ["# Zenloop resource measurements", "", f"Integrity: {'PASS' if report['valid'] else 'FAIL'}. "
             "Per-client RSS budget: 32,000,000 bytes. Exceedances are reported, not performance gates.", "",
             "| Case | Build | Trials | Median client peak MiB | Maximum MiB | Over budget |",
             "|---|---|---:|---:|---:|---:|"]
    for group in report["groups"]:
        peak = group["client_peak_rss_bytes"]
        median = f"{peak['median']/2**20:.2f}" if peak else "n/a"
        maximum = f"{peak['maximum']/2**20:.2f}" if peak else "n/a"
        lines.append(f"| {group['case']} | {group['variant']} | {group['samples']} | {median} | {maximum} | {group['budget_exceedances']} |")
    lines += ["", "| Case | Build | Client CPU s (median) | Retained Go heap MiB | Allocated MiB | Provider requests | Provider request MiB | Tool text MiB | Replay MiB |",
              "|---|---|---:|---:|---:|---:|---:|---:|---:|"]
    for group in report["groups"]:
        rows = [r for r in report["trials"] if r["case"] == group["case"] and r["variant"] == group["variant"]]
        def median(path, divisor=1):
            values = []
            for row in rows:
                value = row
                for part in path:
                    value = value.get(part) if isinstance(value, dict) else None
                if value is not None:
                    values.append(value / divisor)
            return f"{statistics.median(values):.2f}" if values else "n/a"
        cells = [median(["process_totals", "client", "cpu_seconds"]),
                 median(["retained_heap_alloc_bytes"], 2**20), median(["go_counter_deltas", "total_alloc"], 2**20),
                 median(["provider_traffic", "provider", "requests"]),
                 median(["provider_traffic", "provider", "request_bytes"], 2**20),
                 median(["logical_ledger", "tool_text_bytes"], 2**20), median(["logical_ledger", "replay_blob_bytes"], 2**20)]
        lines.append(f"| {group['case']} | {group['variant']} | " + " | ".join(cells) + " |")
    lines += ["", "Raw checkpoints contain logical data, Go heap/allocation counters, process CPU/I/O and provider/Valkey traffic. "
              "CPU percentages use one core = 100%. Fixture, Garden, Valkey and controller costs are separate. "
              "Sampled RSS may miss short peaks; client lifetime HWM is also recorded. Logical bytes are not heap ownership. "
              "Diagnostics are excluded from this table; missing measurements are null.", ""]
    lines.extend("- " + error for error in report["errors"])
    return "\n".join(lines) + "\n"
