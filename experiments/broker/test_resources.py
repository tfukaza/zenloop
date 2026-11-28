"""Independent resource-accounting expectations; no real inference or Valkey."""
import copy
import hashlib
import json
import os
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from integrated_measure import Process, validate_deliveries
from resources import cases, compare_manifests, execute_schedule, main, run_trial, schedule
from resources_report import (counter_delta, process_delta, summarize, trial_metrics,
                              publication_ledger, validate_model_activity, validate_trial, validate_workload)


def sample(pid=11, created=10, cpu=1.25, io=None):
    return dict(pid=pid, created=created, cpu_seconds=cpu, rss_bytes=20_000_000, io=io)


def reply(provider="fake"):
    traffic = dict(requests=400, request_bytes=1000, response_bytes=2000, failures=0)
    if provider == "fake":
        traffic = dict.fromkeys(traffic, 0)
    stats = dict(heap_alloc=1_024_000, heap_inuse=2_000_000, heap_sys=4_000_000,
                 total_alloc=8_000_000, mallocs=1000, num_gc=2, goroutines=12,
                 http={"provider": traffic, "control": dict(requests=0, request_bytes=0, response_bytes=0, failures=0)})
    return dict(stats=stats, ledger=dict(rounds=200, tool_calls=200, model_calls=400,
                                        tool_text_bytes=819200, replay_blob_bytes=0 if provider == "fake" else 204800))


def fixture():
    return dict(models=4, tool_calls=200, completions=200, requests=400, errors=[],
                traffic={"provider": dict(requests=400, request_bytes=1000, response_bytes=2000, failures=0),
                         "control": dict(requests=7)})


def workload(provider="fake"):
    return dict(name="test", scenario="history", provider=provider, agents=4, active=4,
                rounds=50, tool_bytes=4096, replay_bytes=0 if provider == "fake" else 1024)


def valid_trial():
    worker = reply()
    processes = dict(client=sample(), service=sample(22), fixture=sample(33))
    checkpoint = dict(worker=worker, processes=processes)
    return dict(case=workload(), repeat=0, variant="candidate", diagnostics=False, valid=True,
                pids={role: dict(pid=s["pid"], created=s["created"]) for role, s in processes.items()},
                checkpoints={name: copy.deepcopy(checkpoint) for name in ["ready", "retained", "released"]},
                client_exit_high_water_rss_bytes=34_000_000,
                phases={"active": dict(seconds=2, first={"11": dict(cpu=1.25), "22": dict(cpu=3)},
                                       last={"11": dict(cpu=1.75), "22": dict(cpu=4)},
                                       peak_rss={"11": 33_000_000, "22": 80_000_000, "33": 90_000_000},
                                       simultaneous_runtime_peak_rss=100_000_000)})


class MatrixTests(unittest.TestCase):
    def test_selected_full_matrix(self):
        planned = cases("full")
        self.assertEqual(len(planned), 57)
        self.assertEqual(len({c["name"] for c in planned}), 57)
        native = [c for c in planned if c["name"].startswith("history-")]
        self.assertEqual(len(native), 24)
        self.assertEqual({(c["provider"], c["active"], c["mode"]) for c in native},
                         {(p, a, m) for p in ["openai", "anthropic", "google", "inception"]
                          for a in [1, 4] for m in ["disabled", "embedded", "remote"]})
        self.assertTrue(all((c["rounds"], c["tool_bytes"], c["replay_bytes"]) == (50, 4096, 1024) for c in native))
        self.assertEqual(sum(c["scenario"] == "queue" for c in planned), 10)
        growth = [c for c in planned if c["scenario"] == "growth"]
        self.assertEqual({c["provider"] for c in growth}, {"fake", "openai"})
        self.assertTrue(all(c["checkpoints"] == [16, 64, 256] and c["tool_bytes"] == 65536 for c in growth))
        self.assertEqual(sum(c["scenario"] == "idle" for c in planned), 10)
        self.assertEqual(sum(c["scenario"] in ["burst", "fanout", "targeted"] for c in planned), 6)

    def test_quick_is_local_and_all_native_adapters(self):
        planned = cases("quick")
        self.assertFalse(any(c["mode"] in ["remote", "bare"] for c in planned))
        self.assertEqual({c["provider"] for c in planned}, {"fake", "openai", "anthropic", "google", "inception"})
        self.assertTrue(all(c["rounds"] == 3 for c in planned if c["scenario"] == "history"))

    def test_full_requires_valkey_before_build(self):
        with patch("resources.prepare_artifacts") as build, self.assertRaises(SystemExit) as exc:
            main(["--suite", "full"])
        self.assertEqual(exc.exception.code, 2)
        build.assert_not_called()


class AccountingTests(unittest.TestCase):
    def test_counter_deltas_null_and_one_core_units(self):
        first = sample(io=dict(read_bytes=100, write_bytes=0))
        last = sample(cpu=1.75, io=dict(read_bytes=140, write_bytes=0))
        result = process_delta(first, last, 2)
        self.assertEqual(result["cpu_seconds"], .5)
        self.assertEqual(result["cpu_percent_one_core"], 25)
        self.assertEqual(result["io"], dict(read_count=None, write_count=None, read_bytes=40, write_bytes=0))
        self.assertEqual(process_delta(first, last, .25)["cpu_percent_one_core"], 200)
        self.assertIsNone(counter_delta(None, 4, "missing"))
        self.assertEqual(process_delta(sample(), sample(cpu=2), 1)["io"],
                         dict(read_count=None, write_count=None, read_bytes=None, write_bytes=None))
        with self.assertRaises(ValueError):
            counter_delta(4, 3, "reset")
        with self.assertRaises(ValueError):
            process_delta(first, {**last, "created": 99}, 2)

    def test_client_budget_excludes_service_fixture_and_retains_outlier(self):
        row = valid_trial()
        metrics = trial_metrics(row)
        self.assertEqual(metrics["client_peak_rss_bytes"], 34_000_000)
        self.assertTrue(metrics["over_32mb_budget"])
        self.assertEqual(metrics["phases"]["active"]["roles"]["client"]["cpu_percent_one_core"], 25)
        row["phases"]["active"]["peak_rss"]["11"] = 32_000_000
        row["client_exit_high_water_rss_bytes"] = 32_000_000
        self.assertFalse(trial_metrics(row)["over_32mb_budget"])
        outlier = copy.deepcopy(row)
        outlier["repeat"] = 1
        outlier["client_exit_high_water_rss_bytes"] = 1_000_000_000
        result = summarize([row, outlier], [row, outlier])
        self.assertTrue(result["valid"])
        self.assertEqual(result["groups"][0]["client_peak_rss_bytes"]["maximum"], 1_000_000_000)

    def test_missing_hwm_requires_explicit_unsupported_and_sample(self):
        row = valid_trial()
        del row["client_exit_high_water_rss_bytes"]
        with self.assertRaises(ValueError):
            validate_trial(row)
        row["high_water_rss_unsupported_reason"] = "test platform has no process HWM"
        metrics = trial_metrics(row)
        self.assertIsNone(metrics["client_exit_high_water_rss_bytes"])
        self.assertEqual(metrics["sampled_client_peak_rss_bytes"], 33_000_000)
        del row["phases"]["active"]["peak_rss"]["11"]
        with self.assertRaises(ValueError):
            validate_trial(row)

    def test_malformed_and_reused_pid_invalidate(self):
        for mutate in [lambda r: r.pop("valid"), lambda r: r.pop("checkpoints"),
                       lambda r: r.update(error="failed"),
                       lambda r: r["phases"]["active"]["peak_rss"].update({"11": float("nan")}),
                       lambda r: r["phases"]["active"]["peak_rss"].update({"11": -1}),
                       lambda r: r["checkpoints"]["retained"]["processes"]["client"].update(created=20),
                       lambda r: r["checkpoints"]["retained"]["worker"]["stats"].pop("heap_alloc")]:
            row = valid_trial()
            mutate(row)
            with self.subTest(row=str(row)[:100]), self.assertRaises((ValueError, KeyError)):
                validate_trial(row)
        row = valid_trial()
        self.assertFalse(summarize([row, row], [row])["valid"])

    def test_worker_fixture_and_control_counts_independent(self):
        validate_workload(workload("openai"), reply("openai"), fixture())
        for field in ["rounds", "tool_calls", "tool_text_bytes", "replay_blob_bytes", "model_calls"]:
            bad = reply("openai")
            bad["ledger"][field] += 1
            with self.subTest(field=field), self.assertRaises(ValueError):
                validate_workload(workload("openai"), bad, fixture())
        for field in ["requests", "tool_calls", "completions"]:
            bad = fixture()
            bad[field] += 1
            with self.subTest(field=field), self.assertRaises(ValueError):
                validate_workload(workload("openai"), reply("openai"), bad)
        for group in ["provider", "control"]:
            fake = reply()
            fake["stats"]["http"][group]["requests"] = 1
            with self.subTest(group=group), self.assertRaises(ValueError):
                validate_workload(workload(), fake)
        for source in ["worker", "fixture"]:
            for field in ["request_bytes", "response_bytes", "failures"]:
                bad_worker, bad_fixture = reply("openai"), fixture()
                counts = bad_worker["stats"]["http"] if source == "worker" else bad_fixture["traffic"]
                counts["provider"][field] += 1
                with self.subTest(source=source, field=field), self.assertRaises(ValueError):
                    validate_workload(workload("openai"), bad_worker, bad_fixture)
        for source in ["worker", "fixture"]:
            bad_worker, bad_fixture = reply("openai"), fixture()
            counts = bad_worker["stats"]["http"] if source == "worker" else bad_fixture["traffic"]
            counts["provider"]["requests"] -= 1
            counts["control"]["requests"] += 1
            with self.subTest(source=source), self.assertRaises(ValueError):
                validate_workload(workload("openai"), bad_worker, bad_fixture)

    def test_noop_compaction_requires_real_callback_count(self):
        case = workload()
        case["compaction"] = True
        row = reply()
        with self.assertRaises(ValueError):
            validate_workload(case, row)
        row["ledger"]["context_checks"] = 400
        validate_workload(case, row)
        row["ledger"]["context_checks"] += 1
        with self.assertRaises(ValueError):
            validate_workload(case, row)

    def test_fanout_unique_and_per_recipient_bytes(self):
        publications = [dict(id="one", bytes=1024, recipients=3), dict(id="two", bytes=1024, recipients=3)]
        self.assertEqual(publication_ledger(publications), dict(publication_body_bytes=2048, recipient_body_bytes=6144))
        with self.assertRaises(ValueError):
            publication_ledger(publications + publications)
        row = valid_trial()
        row["publications"] = publications
        row["checkpoints"]["retained"]["worker"]["ledger"]["delivered_body_bytes"] = 2048
        with self.assertRaises(ValueError):
            validate_trial(row)
        row["checkpoints"]["retained"]["worker"]["ledger"]["delivered_body_bytes"] = 6144
        validate_trial(row)

    def test_targeted_arrival_does_not_wake_unrelated_agents(self):
        case = dict(scenario="targeted", active=0, rounds=0)
        fixture = dict(model_requests={"a": 2, "b": 1}, observations=[{"model": "a"}, {"model": "a"}, {"model": "b"}])
        validate_model_activity(case, fixture, ["a", "b", "idle"])
        for counts in [{"a": 2, "b": 1, "idle": 1}, {"a": 1, "b": 1}, {"a": 2, "b": 1, "unknown": 1}]:
            with self.assertRaises(ValueError):
                validate_model_activity(case, {**fixture, "model_requests": counts}, ["a", "b", "idle"])

    def test_delivery_identity_payload_and_duplicates(self):
        publication = dict(id="m1", queue="q1", **{"from": "sender"}, sequence=1, sent_ns=10, bytes=1024, recipients=1)
        observation = dict(message_id="m1", model="model1", queue="q1", **{"from": "sender"},
                           sequence=1, sent_ns=10, seen_ns=11, bytes=1024)
        validate_deliveries({"observations": [observation]}, [publication], {"q1": ["model1"]})
        for field, value in [("bytes", 1023), ("sequence", 2), ("model", "wrong"), ("from", "wrong"), ("queue", "wrong")]:
            with self.subTest(field=field), self.assertRaises(RuntimeError):
                validate_deliveries({"observations": [{**observation, field: value}]}, [publication], {"q1": ["model1"]})
        for bad in [[], [observation, observation]]:
            with self.assertRaises(RuntimeError):
                validate_deliveries({"observations": bad}, [publication], {"q1": ["model1"]})


class ComparisonAndFailureTests(unittest.TestCase):
    def test_interleave_and_manifest_compatibility(self):
        planned = [workload()]
        ordered = schedule(planned, 2, compare=True)
        self.assertEqual([r["variant"] for r in ordered], ["baseline", "candidate", "candidate", "baseline"])
        manifest = dict(schema_version=1, cases=planned, go="go1.27", go_env={"GOARCH": "arm64"}, platform="test",
                        architecture="arm64", runtime_environment={}, valkey=None, artifacts={}, directory="/tmp")
        compare_manifests(manifest, copy.deepcopy(manifest))
        for field, value in [("go", "go1.26"), ("valkey_sha256", "different-build"), ("cases", [{**workload(), "rounds": 49}])]:
            with self.assertRaises(ValueError):
                compare_manifests(manifest, {**manifest, field: value})
        with self.assertRaises(ValueError):
            compare_manifests(manifest, {**manifest, "artifacts": {"proxy": {}}})
        changed = {**manifest, "artifacts": {"worker": {"file": "does-not-exist", "sha256": "bad"}}}
        with self.assertRaises(ValueError):
            compare_manifests(changed, {**manifest, "artifacts": copy.deepcopy(changed["artifacts"])})
        with tempfile.TemporaryDirectory() as temporary:
            path = Path(temporary) / "worker"
            path.write_bytes(b"changed binary")
            baseline = {**manifest, "directory": temporary,
                        "artifacts": {"worker": {"file": "worker", "sha256": "wrong"}}}
            with patch("resources.Process") as process, self.assertRaises(ValueError):
                compare_manifests(baseline, {**manifest, "artifacts": copy.deepcopy(baseline["artifacts"])})
            process.assert_not_called()
            original = dict(baseline["artifacts"]["worker"], sha256=hashlib.sha256(path.read_bytes()).hexdigest(),
                            build_settings={"vcs.revision": "old", "vcs.modified": "false", "GOARCH": "arm64", "-race": "false", "-tags": "all"})
            updated = copy.deepcopy(original)
            updated["build_settings"].update({"vcs.revision": "new", "vcs.modified": "true"})
            baseline["artifacts"]["worker"] = original
            candidate = {**manifest, "artifacts": {"worker": updated}}
            compare_manifests(baseline, candidate)
            for field, value in [("GOARCH", "amd64"), ("-race", "true"), ("-tags", "different")]:
                changed = copy.deepcopy(candidate)
                changed["artifacts"]["worker"]["build_settings"][field] = value
                with self.subTest(field=field), self.assertRaises(ValueError):
                    compare_manifests(baseline, changed)
        row = valid_trial()
        diagnostic = copy.deepcopy(row)
        diagnostic.update(diagnostics=True, client_exit_high_water_rss_bytes=1_000_000_000)
        report = summarize([row, diagnostic], [row, diagnostic])
        self.assertEqual(len(report["trials"]), 1)
        self.assertEqual(report["diagnostic_trials"], 1)

    def test_failure_persists_protocol_and_cleanup_errors_and_remaining_schedule(self):
        with tempfile.TemporaryDirectory() as temporary:
            base = Path(temporary)
            script = base / "bad-worker"
            script.write_text("#!/usr/bin/env python3\nimport time\nprint('bad JSON',flush=True)\ntime.sleep(60)\n")
            script.chmod(0o700)
            args = SimpleNamespace(output=base, valkey=None)
            processes = []

            class CleanupFailure(Process):
                def __init__(self, *args, **kwargs):
                    super().__init__(*args, **kwargs)
                    processes.append(self)

                def stop(self):
                    super().stop()
                    raise RuntimeError("injected cleanup failure")

            item = dict(case=cases("quick")[1], repeat=0, variant="candidate", diagnostics=False)
            with patch("resources.Process", CleanupFailure):
                row = run_trial(args, item, 0, {"worker": script})
            self.assertFalse(row["valid"])
            self.assertIn("JSONDecodeError", row["error"])
            self.assertIn("injected cleanup failure", str(row["cleanup_errors"]))
            self.assertTrue(all(p.proc.poll() is not None for p in processes))
            self.assertEqual(json.loads((base / "trial-0000" / "result.json").read_text()), row)
            other = base / "schedule"
            other.mkdir()
            args.output = other
            with patch("resources.run_trial", return_value=row) as run:
                rows = execute_schedule(args, [item, {**item, "repeat": 1}], {"candidate": {}})
            self.assertEqual(run.call_count, 1)
            self.assertEqual(len(rows), 2)
            self.assertIn("not run", rows[1]["error"])
            self.assertTrue((other / "trial-0001" / "result.json").exists())


if __name__ == "__main__":
    unittest.main()
