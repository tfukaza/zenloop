import contextlib
import importlib.util
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import MagicMock, patch


spec = importlib.util.spec_from_file_location("integration_runner", Path(__file__).with_name("test-integration.py"))
runner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(runner)


def event(action, test="", package=runner.SERVICE_PACKAGE):
    return {"Action": action, "Package": package, "Test": test}


class ReportTests(unittest.TestCase):
    def test_pass_allows_only_service_subprocess_fixture_skip(self):
        events = [event("skip", runner.SUBPROCESS_FIXTURE), event("pass", "TestRemote"), event("pass")]
        self.assertEqual(runner.report_errors(events), [])

    def test_failure_and_skip_cases_are_rejected(self):
        for rejected in [event("skip", "TestRemote"), event("skip", "TestRemote/subcase"),
                         event("skip"), event("skip", runner.SUBPROCESS_FIXTURE, "other/package"),
                         event("fail", "TestRemote"), event("fail")]:
            with self.subTest(rejected=rejected):
                self.assertTrue(runner.report_errors([rejected, event("pass")]))

    def test_missing_service_completion_is_rejected(self):
        for events in [[], [event("pass", "TestRemote")], [event("pass", package="other/package")]]:
            with self.subTest(events=events):
                self.assertTrue(runner.report_errors(events))

    def test_go_failure_is_not_hidden_by_service_pass(self):
        with tempfile.TemporaryDirectory() as directory:
            binary = Path(directory) / "valkey-server"
            binary.touch(mode=0o700)
            process = MagicMock()
            process.__enter__.return_value = process
            process.stdout = io.StringIO(json.dumps(event("pass")) + "\n")
            process.wait.return_value = 1
            with patch.dict("os.environ", {"ZENLOOP_TEST_VALKEY_BINARY": str(binary)}), \
                 patch.object(runner.subprocess, "Popen", return_value=process), \
                 contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(runner.main(), 1)

    def test_missing_binary_fails_before_running_tests(self):
        with patch.dict("os.environ", {"ZENLOOP_TEST_VALKEY_BINARY": "relative/path"}), \
             patch.object(runner.subprocess, "Popen") as start, \
             contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(runner.main(), 1)
            start.assert_not_called()


if __name__ == "__main__":
    unittest.main()
