"""Single-container demo checks; Docker cases require ZENLOOP_DOCKER_TESTS=1."""

import http.server
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest import mock

from ..local_keychain import repository_demo as demo
from ..local_keychain.test_repository_demo import REPORT, REQUIRED, read_data
from . import container_demo as container


class RunnerTests(unittest.TestCase):
    def test_live_gate_precedes_work(self):
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / "run"
            env = os.environ.copy()
            env.pop("ZENLOOP_LIVE_TESTS", None)
            result = subprocess.run([sys.executable, "-m", container.__name__,
                                     "--image", "missing", "--model", "fixture-model",
                                     "--output", str(output)], env=env, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("ZENLOOP_LIVE_TESTS", result.stderr)
            self.assertFalse(output.exists())

    def test_missing_key_precedes_docker(self):
        with tempfile.TemporaryDirectory() as temp, mock.patch.dict(os.environ, {}, clear=True), \
                mock.patch.object(container.subprocess, "run") as run:
            with self.assertRaises(ValueError):
                container.run_demo("unused", "fixture-model", Path(temp) / "run")
            run.assert_not_called()

    def test_output_collision_preserves_data(self):
        with tempfile.TemporaryDirectory() as temp, \
                mock.patch.dict(os.environ, {"ANTHROPIC_API_KEY": "synthetic"}):
            output = Path(temp)
            marker = output / "keep"
            marker.write_text("existing")
            with self.assertRaises((ValueError, FileExistsError)):
                container.run_demo("unused", "fixture-model", output)
            self.assertEqual(marker.read_text(), "existing")

    def test_interruption_retains_failure_and_removes_container(self):
        info = subprocess.CompletedProcess([], 0, stdout="sha256:fixture linux/arm64", stderr="")
        cleanup = subprocess.CompletedProcess([], 0, stdout="removed", stderr="")
        with tempfile.TemporaryDirectory() as temp, \
                mock.patch.dict(os.environ, {"ANTHROPIC_API_KEY": "synthetic"}), \
                mock.patch.object(container.subprocess, "run", side_effect=[info, KeyboardInterrupt(), cleanup]) as run:
            output = Path(temp) / "run"
            with self.assertRaises(KeyboardInterrupt):
                container.run_demo("fixture-image", "fixture-model", output)
            name = json.loads((output / "run.json").read_text())["container_name"]
            self.assertEqual(run.call_args_list[-1].args[0], ["docker", "rm", "--force", name])
            self.assertEqual(json.loads((output / "validation.json").read_text())["status"], "failed")
            self.assertFalse((output / "report.md").exists())

    def test_report_write_failure_retains_failed_validation(self):
        original_write = Path.write_text
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / "run"

            def write(path, text, *args, **kwargs):
                if path.name == "report.md":
                    raise OSError("synthetic report write failure")
                return original_write(path, text, *args, **kwargs)

            def execute(args, **_kwargs):
                if args[1] == "run":
                    original_write(output / "result.json", json.dumps({"text": "report"}))
                return subprocess.CompletedProcess(args, 0, stdout="fixture-image", stderr="")

            with mock.patch.dict(os.environ, {"ANTHROPIC_API_KEY": "synthetic"}), \
                    mock.patch.object(container.subprocess, "run", side_effect=execute), \
                    mock.patch.object(demo, "validate", return_value={"status": "passed"}), \
                    mock.patch.object(Path, "write_text", write):
                with self.assertRaises(ValueError):
                    container.run_demo("fixture-image", "fixture-model", output)
            self.assertEqual(json.loads((output / "validation.json").read_text())["status"], "failed")
            self.assertFalse((output / "report.md").exists())

    def test_container_path_mapping_is_narrow(self):
        with tempfile.TemporaryDirectory() as temp:
            workspace = Path(temp)
            self.assertEqual(demo.fixture_path(workspace, "/workspace/stock.go", "/workspace"), "stock.go")
            for path in ("/workspace-other/stock.go", "/etc/passwd", "/workspace/../etc/passwd", "../outside"):
                with self.subTest(path=path), self.assertRaises(ValueError):
                    demo.fixture_path(workspace, path, "/workspace")


@unittest.skipUnless(os.environ.get("ZENLOOP_DOCKER_TESTS") == "1", "set ZENLOOP_DOCKER_TESTS=1")
class DockerTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.output = Path(self.temp.name) / "run"
        self.image = os.environ.get("ZENLOOP_CODE_IMAGE", "zenloop-code:demo")
        subprocess.run(["docker", "image", "inspect", self.image], check=True, capture_output=True)
        self.sentinel = "container-demo-synthetic-credential"
        patch = mock.patch.dict(os.environ, {"ANTHROPIC_API_KEY": self.sentinel,
                                            "ZENLOOP_UNRELATED_SECRET": "unrelated-sentinel"})
        patch.start()
        self.addCleanup(patch.stop)

    def serve(self, mode="success"):
        requests, failures = [], []
        release = threading.Event()
        case = self

        class Provider(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def do_POST(self):
                try:
                    raw = self.rfile.read(int(self.headers["Content-Length"]))
                    case.assertNotIn(case.sentinel.encode(), raw)
                    body = json.loads(raw)
                    requests.append(body)
                    case.assertEqual(self.path, "/v1/messages")
                    case.assertEqual(self.headers.get("Authorization"), "Bearer " + case.sentinel)
                    case.assertEqual(body["model"], "fixture-model")
                    case.assertEqual({tool["name"] for tool in body["tools"]}, {"read", "glob", "search"})
                    case.assertTrue(body.get("system"))
                    case.assertEqual(body["messages"][0]["role"], "user")
                    case.assertIn(demo.PROMPT.strip(), json.dumps(body["messages"][0]).replace("\\n", "\n"))
                    if mode == "timeout":
                        release.wait(20)
                        return
                    if mode == "reject":
                        payload, status = {"error": {"type": "authentication_error", "message": "synthetic rejection"}}, 401
                    else:
                        if len(requests) == 1:
                            content = [{"type": "tool_use", "id": f"native-{i}", "name": "read",
                                        "input": {"path": "/workspace/" + name}} for i, name in enumerate(REQUIRED)]
                            reason = "tool_use"
                        else:
                            case.assertEqual(len(requests), 2)
                            results = [block for message in body["messages"] for block in message["content"]
                                       if block["type"] == "tool_result"]
                            case.assertEqual({item["tool_use_id"] for item in results}, {f"native-{i}" for i in range(3)})
                            case.assertEqual(len(results), 3)
                            for item in results:
                                index = int(item["tool_use_id"].split("-")[1])
                                envelope = json.loads(item["content"][0]["text"])
                                expected = read_data(REQUIRED[index])
                                expected["path"] = "/workspace/" + REQUIRED[index]
                                case.assertFalse(item["is_error"])
                                case.assertIsNone(envelope["error"])
                                case.assertEqual(envelope["data"], expected)
                            content, reason = [{"type": "text", "text": REPORT}], "end_turn"
                        payload, status = {"id": "fixture-response", "type": "message", "role": "assistant",
                                           "model": "fixture-model", "content": content, "stop_reason": reason,
                                           "usage": {"input_tokens": 50, "output_tokens": 20}}, 200
                except Exception as error:
                    failures.append(str(error))
                    payload, status = {"error": {"type": "invalid_request_error", "message": "fixture assertion failed"}}, 400
                encoded = json.dumps(payload).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(encoded)))
                self.end_headers()
                try:
                    self.wfile.write(encoded)
                except BrokenPipeError:
                    pass

        server = http.server.ThreadingHTTPServer(("0.0.0.0", 0), Provider)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.addCleanup(release.set)
        return f"http://host.docker.internal:{server.server_port}", requests, failures

    def assert_removed(self):
        name = json.loads((self.output / "run.json").read_text())["container_name"]
        result = subprocess.run(["docker", "container", "inspect", name], capture_output=True)
        self.assertNotEqual(result.returncode, 0, "demo container was not removed")

    def test_real_container_report_and_credential_boundary(self):
        endpoint, requests, failures = self.serve()
        result = container.run_demo(self.image, "fixture-model", self.output, base_url=endpoint)
        self.assertEqual(failures, [])
        self.assertEqual(len(requests), 2)
        self.assertEqual(result["status"], "passed")
        self.assertEqual(result["tool_calls"], 3)
        self.assertEqual((self.output / "report.md").read_text().strip(), REPORT.strip())
        config = json.loads((self.output / "workspace/.zenloop/config.yaml").read_text())
        self.assertEqual(config["session"]["clients"]["anthropic"]["connection"]["credential"], {"source": "env", "variable": "ANTHROPIC_API_KEY"})
        for path in self.output.rglob("*"):
            if path.is_file():
                self.assertNotIn(self.sentinel.encode(), path.read_bytes(), str(path))
        for args in (["image", "inspect", self.image], ["history", "--no-trunc", self.image]):
            result = subprocess.run(["docker"] + args, check=True, capture_output=True)
            self.assertNotIn(self.sentinel.encode(), result.stdout)
        self.assert_removed()

    def test_writable_mounts_nonroot_and_no_unrelated_environment(self):
        demo.prepare(self.output, "fixture-model")
        (self.output / "transcripts").mkdir()
        command = container.command(self.image, self.output, "zenloop-probe-" + str(os.getpid()))
        image_index = command.index(self.image)
        command[image_index:image_index] = ["--entrypoint", "/bin/sh"]
        command[image_index + 3:] = ["-c", 'test "$(id -u)" != 0 && test -z "$ZENLOOP_UNRELATED_SECRET" && touch /workspace/probe /artifacts/probe && rm /workspace/probe /artifacts/probe']
        # The probe does not run agent code; remove it even if its assertions fail.
        name = command[command.index("--name") + 1]
        try:
            result = subprocess.run(command, capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stderr)
        finally:
            subprocess.run(["docker", "rm", "-f", name], capture_output=True, timeout=15)

    def test_rejection_and_timeout_keep_failure_evidence_and_remove_container(self):
        for mode in ("reject", "timeout"):
            with self.subTest(mode=mode):
                self.output = Path(self.temp.name) / mode
                endpoint, requests, failures = self.serve(mode)
                with self.assertRaises(ValueError):
                    container.run_demo(self.image, "fixture-model", self.output,
                                       timeout=3 if mode == "timeout" else 30, base_url=endpoint)
                self.assertEqual(failures, [])
                self.assertTrue(requests, "fixture endpoint was never reached")
                self.assertEqual(json.loads((self.output / "validation.json").read_text())["status"], "failed")
                self.assertFalse((self.output / "report.md").exists())
                self.assert_removed()


if __name__ == "__main__":
    unittest.main()
