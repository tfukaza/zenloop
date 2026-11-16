"""Offline lifecycle and evidence contracts for the one-task development pilot."""

import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

import run as pilot


class RunnerTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.output = self.root / "run"
        self.proof = self.root / "qualification.json"
        self.proof.write_text(json.dumps({
            "status": "passed", "solver_image": "sha256:solver", "harnesses": ["zenloop", "pi", "claude"],
            "versions": {h: {"status": "passed"} for h in pilot.adapters.HARNESSES},
            "adapters": {"status": "passed", "harnesses": [{"harness": h, "status": "passed", "resources": {"status": "passed"}} for h in pilot.adapters.HARNESSES]},
            "environment": {"status": "passed", "image_identity": "original-image", "baseline": {"status": "baseline_verified"},
                            "reference": {"status": "resolved"}}}))
        (self.root / "problem_statement.md").write_text("Fix the historical issue.")
        self.setup = {"solver_image": "sha256:solver", "task_dir": str(self.root),
                      "zenloop_sha256": "frozen-binary", "task": pilot.manifest()["task"], "image_identity": "original-image"}

    def test_live_gate_and_missing_key_precede_setup_and_docker(self):
        for env in ({}, {"ZENLOOP_LIVE_TESTS": "1"}):
            with self.subTest(env=env), mock.patch.dict(os.environ, env, clear=True), \
                    mock.patch.object(pilot.environment, "load_setup") as load:
                with self.assertRaises(ValueError):
                    pilot.compare(self.root, self.proof, self.output, pilot.adapters.HARNESSES)
                load.assert_not_called()
                self.assertFalse(self.output.exists())

    def compare(self, attempt):
        with mock.patch.dict(os.environ, {"ZENLOOP_LIVE_TESTS": "1", "ANTHROPIC_API_KEY": "synthetic"}), \
                mock.patch.object(pilot.environment, "load_setup", return_value=self.setup), \
                mock.patch.object(pilot, "attempt", side_effect=attempt):
            return pilot.compare(self.root, self.proof, self.output, pilot.adapters.HARNESSES)

    def test_exactly_one_fresh_attempt_each_zenloop_first_and_identical_prompt(self):
        calls = []

        def attempt(state, setup, output, harness, prompt):
            calls.append((harness, output, prompt))
            return {"harness": harness, "execution": {"status": "error" if harness == "zenloop" else "completed"},
                    "qualified": True, "grade": {"status": "unresolved"}}

        result = self.compare(attempt)
        self.assertEqual([c[0] for c in calls], ["zenloop", "pi", "claude"])
        self.assertEqual(len({c[1] for c in calls}), 3)
        self.assertEqual(len({c[2] for c in calls}), 1)
        self.assertEqual(len(result["attempts"]), 3)
        self.assertIn("zenloop | error", (self.output / "REPORT.md").read_text())

    def test_prior_output_is_preserved_without_any_attempt(self):
        self.output.mkdir()
        (self.output / "keep").write_text("original")
        calls = mock.Mock()
        with self.assertRaises(FileExistsError):
            self.compare(calls)
        calls.assert_not_called()
        self.assertEqual((self.output / "keep").read_text(), "original")

    def test_wrong_image_qualification_cannot_enable_paid_attempts(self):
        self.proof.write_text('{"status":"passed","solver_image":"other"}')
        calls = mock.Mock()
        with self.assertRaises(ValueError):
            self.compare(calls)
        calls.assert_not_called()
        self.assertFalse(self.output.exists())

    def test_official_pass_and_candidate_test_failure_are_separate(self):
        row = {"harness": "zenloop", "execution": {"status": "completed"},
               "qualified": True, "grade": {"status": "resolved"},
               "candidate_validation": {"status": "failed"}}
        report = pilot.report_markdown({"attempts": [row]})
        self.assertIn("| resolved |", report)
        self.assertIn("| zenloop | failed |", report)
        self.assertEqual(row["grade"]["status"], "resolved")

    def test_nonzero_tool_command_is_reported_as_feedback(self):
        path = self.root / "transcripts/session/agent.jsonl"
        path.parent.mkdir(parents=True)
        call = {"id": "call1", "arguments": {"command": "python test.py"}}
        results = [{"call_id": "call1", "data": {"exit_code": 1, "stderr": "AssertionError"}},
                   {"call_id": "call2", "data": {"exit_code": 0}}]
        path.write_text(json.dumps({"message": {"Message": {"tool_calls": [call], "tool_results": results}}}) + "\n")
        result = pilot.tool_failures("zenloop", self.root)
        self.assertEqual(result["count"], 1)
        self.assertEqual(result["commands"][0]["command"], "python test.py")
        self.assertEqual(result["commands"][0]["diagnostic"], "AssertionError")
        self.assertEqual(pilot.tool_failures("pi", self.root)["status"], "unavailable")

    def test_interruption_is_retained_without_retry(self):
        calls = mock.Mock(side_effect=KeyboardInterrupt)
        with self.assertRaises(KeyboardInterrupt):
            self.compare(calls)
        self.assertEqual(calls.call_count, 1)
        self.assertEqual(json.loads((self.output / "run.json").read_text())["status"], "interrupted")

    def test_selected_harness_proof_cannot_authorize_another_harness(self):
        proof = json.loads(self.proof.read_text())
        proof.update(harnesses=["zenloop"], versions={"zenloop": {"status": "passed"}},
                     adapters={"status": "passed", "harnesses": [{"harness": "zenloop", "status": "passed", "resources": {"status": "passed"}}]})
        pilot.validate_qualification(proof, self.setup, ("zenloop",))
        with self.assertRaises(ValueError):
            pilot.validate_qualification(proof, self.setup, ("pi",))
        proof["harnesses"].append("pi")
        with self.assertRaises(ValueError):
            pilot.validate_qualification(proof, self.setup, ("pi",))
        for names in (None, [], ["zenloop", "zenloop"], ["unknown"]):
            with self.subTest(names=names), self.assertRaises(ValueError):
                pilot.validate_qualification(dict(proof, harnesses=names), self.setup, ("zenloop",))

    def test_qualification_requires_resource_proof(self):
        proof = json.loads(self.proof.read_text())
        del proof["adapters"]["harnesses"][0]["resources"]
        with self.assertRaises(ValueError):
            pilot.validate_qualification(proof, self.setup, ("zenloop",))

    def test_resource_tables_keep_missing_values_unknown(self):
        run = {"attempts": [{"harness": "zenloop", "execution": {"resources": {
            "harness": {"average_memory_bytes": 2 * 1048576, "sampled_peak_memory_bytes": 3 * 1048576,
                        "cpu_total_seconds": 0.25, "average_cpu_percent": 5},
            "container": {"network_rx_bytes": 1048576, "network_tx_bytes": 2097152}}}}]}
        text = "\n".join(pilot.resource_tables(run))
        self.assertIn("| zenloop | 2.000 | 3.000 | 0.250 | 5.000 | N/A | N/A |", text)
        self.assertIn("| zenloop | 1.000 | 2.000 |", text)

    def test_selected_qualification_still_requires_historical_tests(self):
        historical = {"status": "passed"}
        with mock.patch.object(pilot.environment, "load_setup", return_value=self.setup), \
                mock.patch.object(pilot, "preflight_versions", return_value={"zenloop": {"status": "passed"}}) as versions, \
                mock.patch.object(pilot.environment, "qualify_environment", return_value=historical) as grading, \
                mock.patch.object(pilot, "adapter_qualification", return_value={"status": "passed"}) as adapter:
            result = pilot.qualify(self.root, self.output, ("zenloop",))
        self.assertEqual(result["status"], "passed")
        self.assertEqual(result["harnesses"], ["zenloop"])
        self.assertEqual(versions.call_args.args[-1], ("zenloop",))
        self.assertEqual(adapter.call_args.args[-1], ("zenloop",))
        grading.assert_called_once()

    def test_report_write_failure_does_not_leave_completed_metadata(self):
        original = Path.write_text

        def write(path, text, *args, **kwargs):
            if path.name == "REPORT.md":
                raise OSError("report write failed")
            return original(path, text, *args, **kwargs)

        def attempt(*args):
            return {"harness": args[3], "execution": {"status": "completed"},
                    "qualified": True, "grade": {"status": "resolved"}}

        with mock.patch.object(Path, "write_text", write), self.assertRaises(OSError):
            self.compare(attempt)
        self.assertEqual(json.loads((self.output / "run.json").read_text())["status"], "failed")

    def test_usage_report_preserves_unknown_and_keeps_cache_counters_separate(self):
        row = {"harness": "zenloop", "execution": {"status": "completed"}, "qualified": True,
               "grade": {"status": "unresolved"}, "audit": {"usage": [
                   {"input_tokens": 10, "output_tokens": 2, "cache_read_input_tokens": 100},
                   {"input_tokens": 20, "output_tokens": 3, "cache_read_input_tokens": 200}]}}
        text = pilot.report_markdown({"attempts": [row]})
        self.assertIn("| zenloop | 30 | N/A | 300 | 5 |", text)


class SolverTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.output = Path(self.temp.name) / "attempt"
        self.commands = []

    def command(self, args, **kwargs):
        self.commands.append(args)
        stdout = "a" * 64 if args[1] == "create" else "1" if "rev-list" in args else ""
        return subprocess.CompletedProcess(args, 0, stdout=stdout, stderr="")

    def test_container_env_uses_tier_two_key_reference_and_native_git_trust(self):
        with mock.patch.object(pilot, "run_command", side_effect=self.command) as run:
            with pilot.Solver("image", self.output, "zenloop", "http://endpoint", "private-key"):
                pass
        create = self.commands[0]
        self.assertIn("ANTHROPIC_API_KEY", create)
        self.assertNotIn("private-key", " ".join(create))
        self.assertEqual(run.call_args_list[0].kwargs["env"]["ANTHROPIC_API_KEY"], "private-key")
        self.assertIn("GIT_CONFIG_VALUE_0=/testbed", create)
        self.assertNotIn("PYTHON_DOTENV_DISABLED=1", create)
        self.assertEqual(self.commands[-1], ["docker", "rm", "--force", "a" * 64])

    def test_invalid_container_identity_is_never_removed(self):
        result = subprocess.CompletedProcess([], 0, stdout="unrelated-container", stderr="")
        with mock.patch.object(pilot, "run_command", return_value=result) as run, self.assertRaises(ValueError):
            with pilot.Solver("image", self.output, "pi", "http://endpoint", "key"):
                pass
        self.assertEqual(run.call_count, 1)

    def test_timeout_and_keyboard_interrupt_cleanup_the_owned_container(self):
        for index, error in enumerate((subprocess.TimeoutExpired("exec", 1), KeyboardInterrupt())):
            output = self.output / str(index)
            with mock.patch.object(pilot, "run_command", side_effect=self.command), \
                    mock.patch.object(pilot.subprocess, "run", side_effect=error):
                if isinstance(error, KeyboardInterrupt):
                    with self.assertRaises(KeyboardInterrupt):
                        with pilot.Solver("image", output, "pi", "http://endpoint", "key") as solver:
                            solver.execute("same task", 1)
                else:
                    with pilot.Solver("image", output, "pi", "http://endpoint", "key") as solver:
                        self.assertEqual(solver.execute("same task", 1)["status"], "timeout")
            self.assertEqual(json.loads((output / "cleanup.json").read_text())["status"], "passed")

    def test_native_failure_and_grading_exception_are_retained(self):
        solver = mock.MagicMock()
        solver.execute.return_value = {"status": "completed"}
        audit = mock.MagicMock()
        audit.summary.return_value = {"qualified": True}
        output = self.output

        def enter(*args):
            (output / "solver").mkdir()
            (output / "solver/stdout.jsonl").write_text('{"stop_reason":"error"}')
            return solver

        solver.__enter__.side_effect = enter
        audit.__enter__.return_value = audit
        with mock.patch.object(pilot, "Solver", return_value=solver), \
                mock.patch.object(pilot, "AuditRelay", return_value=audit), \
                mock.patch.object(pilot.patches, "capture", return_value={}), \
                mock.patch.object(pilot.patches, "create_patch", return_value="patch"), \
                mock.patch.dict(os.environ, {"ANTHROPIC_API_KEY": "key"}), \
                mock.patch.object(pilot.environment, "evaluate", side_effect=ValueError("missing grading asset")):
            result = pilot.attempt(Path(self.temp.name), {"solver_image": "image", "task": pilot.manifest()["task"]}, output, "zenloop", "task")
        self.assertEqual(result["execution"]["status"], "error")
        self.assertEqual(result["grade"]["status"], "error")
        self.assertEqual(json.loads((output / "result.json").read_text()), result)
        predictions = [json.loads(line) for line in (output / "predictions.jsonl").read_text().splitlines()]
        self.assertEqual(len(predictions), 1)
        self.assertEqual(predictions[0]["instance_id"], "pallets__flask-4045")
        self.assertEqual(predictions[0]["model_name_or_path"], "zenloop-" + pilot.adapters.MODEL)


if __name__ == "__main__":
    unittest.main()
