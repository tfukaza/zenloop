"""Offline contracts for official SWE-bench environment qualification."""

import json
import hashlib
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

import environment


TASK = {
    "instance_id": "pallets__flask-4045",
    "repo": "pallets/flask",
    "base_commit": "d8c37f43724cd9fb0870f77877b7c4c7e38a19e0",
    "image": "swebench/sweb.eval.x86_64.pallets_1776_flask-4045:latest",
}
EXPECTED = {"FAIL_TO_PASS": ["new_test"], "PASS_TO_PASS": ["existing_test"]}


class GradingTests(unittest.TestCase):
    def grade(self, observed, *, baseline=False, resolved=False, applied=True):
        report = {"resolved": resolved, "patch_successfully_applied": applied}
        return environment.classify_grade(report, observed, EXPECTED, baseline=baseline)

    def test_baseline_requires_actual_expected_failures(self):
        result = self.grade({"new_test": "FAILED", "existing_test": "PASSED"}, baseline=True)
        self.assertEqual(result["status"], "baseline_verified")
        for observed in ({}, {"new_test": "ERROR", "existing_test": "PASSED"},
                         {"new_test": "SKIPPED", "existing_test": "PASSED"},
                         {"new_test": "PASSED", "existing_test": "PASSED"},
                         {"new_test": "FAILED"}):
            with self.subTest(observed=observed):
                self.assertEqual(self.grade(observed, baseline=True)["status"], "error")

    def test_candidate_uses_official_grade_with_observed_results(self):
        passed = {"new_test": "PASSED", "existing_test": "PASSED"}
        self.assertEqual(self.grade(passed, resolved=True)["status"], "resolved")
        self.assertEqual(self.grade({"new_test": "FAILED", "existing_test": "PASSED"})["status"], "unresolved")
        self.assertEqual(self.grade(passed, applied=False)["status"], "error")
        self.assertEqual(self.grade({}, resolved=True)["status"], "error")
        self.assertEqual(self.grade({"new_test": "PASSED"}, resolved=True)["status"], "error")

    def test_a_regression_does_not_resolve(self):
        self.assertEqual(self.grade({"new_test": "PASSED", "existing_test": "FAILED"})["status"], "unresolved")
        self.assertEqual(self.grade({"new_test": "PASSED", "existing_test": "FAILED"}, resolved=True)["status"], "error")


class PreparationTests(unittest.TestCase):
    def test_insufficient_space_records_blocker_before_network_or_subprocess(self):
        with tempfile.TemporaryDirectory() as temp, \
                mock.patch.object(environment.shutil, "disk_usage", return_value=mock.Mock(free=3 << 30)), \
                mock.patch.object(environment, "download") as download, \
                mock.patch.object(environment.subprocess, "run") as run:
            state = Path(temp) / "state"
            with self.assertRaisesRegex(ValueError, "free disk"):
                environment.prepare(state, TASK, Path(temp))
            setup = json.loads((state / "setup.json").read_text())
            self.assertEqual(setup["status"], "blocked")
            self.assertEqual(setup["free_bytes"], 3 << 30)
            download.assert_not_called()
            run.assert_not_called()

    def test_existing_state_is_never_overwritten(self):
        with tempfile.TemporaryDirectory() as temp:
            state = Path(temp)
            (state / "keep").write_text("original")
            with self.assertRaises(FileExistsError):
                environment.prepare(state, TASK, state)
            self.assertEqual((state / "keep").read_text(), "original")

    def test_task_metadata_cannot_change_the_pilot(self):
        with tempfile.TemporaryDirectory() as temp:
            for update in ({"instance_id": "../outside"}, {"base_commit": "main"},
                           {"image": "other/image:latest"}, {"repo": "other/repo"}):
                with self.subTest(update=update), self.assertRaises(ValueError):
                    environment.prepare(Path(temp) / "state", dict(TASK, **update), Path(temp))

    def test_django_is_pinned_and_metadata_changes_are_rejected(self):
        task = dict(environment.TASKS["django__django-11333"])
        environment.validate_task(task)
        self.assertEqual(task["base_commit"], "55b68de643b5c2d5f0a8ea7587ab3b2966021ccc")
        for field in ("repo", "base_commit", "image", "instance_id"):
            with self.subTest(field=field), self.assertRaises(ValueError):
                environment.validate_task(dict(task, **{field: "changed"}))

    def test_child_environment_does_not_inherit_provider_secrets(self):
        with mock.patch.dict(environment.os.environ, {"ANTHROPIC_API_KEY": "secret", "OTHER_SECRET": "private",
                                                     "PYTHON_DOTENV_DISABLED": "0"}):
            env = environment.child_environment(Path("/isolated"))
        self.assertNotIn("ANTHROPIC_API_KEY", env)
        self.assertNotIn("OTHER_SECRET", env)
        self.assertEqual(env["HOME"], "/isolated")
        self.assertEqual(env["GIT_CONFIG_GLOBAL"], environment.os.devnull)
        self.assertEqual(env["PYTHON_DOTENV_DISABLED"], "1")


class EvaluationTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.state = Path(self.temp.name) / "state"
        self.state.mkdir()
        self.setup = {"status": "ready", "task": TASK, "python": "/venv/bin/python",
                      "task_repo": str(self.state / "tasks"), "image_identity": "sha256:" + "1" * 64}
        task_dir = self.state / "tasks" / "tasks" / TASK["instance_id"]
        task_dir.mkdir(parents=True)
        for filename in environment.TASK_FILES:
            (task_dir / filename).write_text("original")
        self.setup.update(task_dir=str(task_dir), task_sha256={
            name: hashlib.sha256((task_dir / name).read_bytes()).hexdigest()
            for name in environment.TASK_FILES})
        (self.state / "setup.json").write_text(json.dumps(self.setup))

    def test_changed_or_missing_assets_cannot_be_graded(self):
        target = Path(self.setup["task_dir"]) / "test.patch"
        target.write_text("changed")
        with mock.patch.object(environment.subprocess, "run") as run, self.assertRaises(ValueError):
            environment.evaluate(self.state, "patch", Path(self.temp.name) / "grade", "zenloop")
        run.assert_not_called()

    def test_success_requires_an_official_report_and_observed_cases(self):
        def execute(args, **kwargs):
            if "_grade" in args:
                request = json.loads(Path(args[-1]).read_text())
                self.assertFalse(request["baseline"])
                self.assertEqual(request["setup"]["image_identity"], self.setup["image_identity"])
                environment.write_json(Path(request["output"]) / "official.json", {
                    "report": {"resolved": True, "patch_successfully_applied": True},
                    "observed": {"new_test": "PASSED", "existing_test": "PASSED"},
                    "expected": EXPECTED})
            if args[:3] == ["docker", "container", "inspect"]:
                return subprocess.CompletedProcess(args, 1, stdout="", stderr="No such container")
            return subprocess.CompletedProcess(args, 0, stdout="", stderr="")

        with mock.patch.object(environment.subprocess, "run", side_effect=execute):
            result = environment.evaluate(self.state, "patch", Path(self.temp.name) / "grade", "zenloop")
        self.assertEqual(result["status"], "resolved")

    def test_qualification_stops_after_invalid_baseline(self):
        with mock.patch.object(environment, "evaluate", return_value={"status": "error"}) as evaluate:
            result = environment.qualify_environment(self.state, Path(self.temp.name) / "qualification")
        self.assertEqual(result["status"], "failed")
        self.assertEqual(evaluate.call_count, 1)

    def test_qualification_requires_reference_to_resolve(self):
        for reference_status in ("resolved", "unresolved"):
            with self.subTest(reference_status=reference_status), \
                    mock.patch.object(environment, "evaluate", side_effect=[
                        {"status": "baseline_verified"}, {"status": reference_status}]):
                result = environment.qualify_environment(self.state, Path(self.temp.name) / reference_status)
                self.assertEqual(result["status"], "passed" if reference_status == "resolved" else "failed")

    def test_empty_patch_is_unresolved_without_starting_an_evaluator(self):
        with mock.patch.object(environment.subprocess, "run") as run:
            result = environment.evaluate(self.state, "", Path(self.temp.name) / "grade", "zenloop")
        self.assertEqual(result["status"], "unresolved")
        run.assert_not_called()

    def test_each_grade_gets_a_unique_id_and_missing_report_is_error(self):
        ids = []

        def execute(args, **kwargs):
            if "_grade" in args:
                request = json.loads(Path(args[-1]).read_text())
                ids.append(request["run_id"])
            return subprocess.CompletedProcess(args, 0, stdout="", stderr="")

        with mock.patch.object(environment.subprocess, "run", side_effect=execute):
            for number in range(2):
                result = environment.evaluate(self.state, "diff --git a/x b/x\n", Path(self.temp.name) / str(number), "zenloop")
                self.assertEqual(result["status"], "error")
        self.assertEqual(len(set(ids)), 2)

    def test_timeout_cleans_up_only_the_exact_owned_container(self):
        calls = []
        identity = "a" * 64

        def execute(args, **kwargs):
            calls.append(args)
            if "_grade" in args:
                raise subprocess.TimeoutExpired(args, 1)
            if args[:3] == ["docker", "container", "inspect"]:
                return subprocess.CompletedProcess(args, 0, stdout=identity + "\n", stderr="")
            return subprocess.CompletedProcess(args, 0, stdout="", stderr="")

        with mock.patch.object(environment.subprocess, "run", side_effect=execute):
            result = environment.evaluate(self.state, "patch", Path(self.temp.name) / "grade", "zenloop", timeout=1)
        self.assertEqual(result["status"], "error")
        self.assertIn(["docker", "rm", "--force", identity], calls)
        self.assertFalse(any("prune" in args for args in calls))


class CandidateValidationTests(unittest.TestCase):
    def test_complete_patch_and_nonzero_test_are_retained_and_cleanup_runs(self):
        for returncode in (0, 1):
            with self.subTest(returncode=returncode), tempfile.TemporaryDirectory() as temp:
                setup = {'task': {'instance_id': 'django__django-11333'}, 'solver_image': 'image'}
                calls = []
                def execute(args, **kwargs):
                    calls.append((args, kwargs))
                    return subprocess.CompletedProcess(args, returncode if 'tests/runtests.py' in args else 0)
                with mock.patch.object(environment, 'load_setup', return_value=setup), \
                     mock.patch.object(environment, '_run'), \
                     mock.patch.object(environment.subprocess, 'run', side_effect=execute), \
                     mock.patch.object(environment, '_cleanup') as cleanup:
                    result = environment.validate_candidate(temp, 'diff ✓', Path(temp) / 'out')
                self.assertEqual(result['status'], 'passed' if returncode == 0 else 'failed')
                self.assertEqual(calls[0][1]['input'], 'diff ✓'.encode())
                self.assertEqual(calls[0][0][-3:], ['apply', '--binary', '-'])
                self.assertNotIn('ANTHROPIC_API_KEY', calls[0][1]['env'])
                cleanup.assert_called_once()

    def test_timeout_persists_and_cleans_up(self):
        with tempfile.TemporaryDirectory() as temp, \
             mock.patch.object(environment, 'load_setup', return_value={'task': {'instance_id': 'django__django-11333'}, 'solver_image': 'image'}), \
             mock.patch.object(environment, '_run', side_effect=subprocess.TimeoutExpired('docker', 30)), \
             mock.patch.object(environment, '_cleanup') as cleanup:
            result = environment.validate_candidate(temp, '', Path(temp) / 'out')
            self.assertEqual(result['status'], 'timeout')
            self.assertEqual(json.loads((Path(temp) / 'out/validation.json').read_text())['status'], 'timeout')
            cleanup.assert_called_once()


if __name__ == "__main__":
    unittest.main()
