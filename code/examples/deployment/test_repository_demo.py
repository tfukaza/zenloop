"""Deterministic checks for the local repository-report demonstration."""

import copy
import hashlib
import http.server
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import time
import unittest

import repository_demo as demo


ROOT = Path(__file__).resolve().parents[3]
REQUIRED = ("README.md", "stock.go", "stock_test.go")
REPORT = (
    "# Repository report\n\n"
    "README.md describes the stock library. stock.go defines Available; "
    "stock_test.go checks its behavior. Available(7, 2) = 5 and "
    "Available(2, 5) = 0.\n"
)


def read_data(name):
    lines = (demo.FIXTURE / name).read_text().splitlines()
    return {
        "path": name,
        "text": "".join(f"{i}: {line}\n" for i, line in enumerate(lines, 1)),
        "start_line": 1,
        "end_line": len(lines),
        "truncated": False,
        "next_line": None,
        "next_cursor": None,
    }


def transcript_message(message):
    return {
        "version": 1,
        "session_id": "session-test",
        "agent_id": "agent-test",
        "task_id": "task-test",
        "kind": "append",
        "message": {"ID": "message-test", "Message": message},
    }


def write_evidence(output, records, result):
    transcript = output / "transcripts" / "session-test" / "agent-test.jsonl"
    transcript.parent.mkdir(parents=True, exist_ok=True)
    transcript.write_text("".join(json.dumps(record) + "\n" for record in records))
    (output / "result.json").write_text(json.dumps(result))


class ValidatorTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.output = Path(self.temp.name) / "run"
        demo.prepare(self.output, "fixture-model")
        calls = [
            {"id": f"call-{i}", "name": "read", "arguments": {"path": name}}
            for i, name in enumerate(REQUIRED)
        ]
        results = [
            {"call_id": f"call-{i}", "name": "read", "data": read_data(name), "error": None}
            for i, name in enumerate(REQUIRED)
        ]
        self.records = [
            transcript_message({"role": "assistant", "tool_calls": calls}),
            transcript_message({"role": "tool", "tool_results": results}),
            transcript_message({"role": "assistant", "text": REPORT}),
        ]
        self.result = {"text": REPORT, "model_calls": 2, "tool_calls": 3, "stop_reason": "complete"}

    def validate(self):
        write_evidence(self.output, self.records, self.result)
        return demo.validate(self.output)

    def test_complete_read_evidence_and_report(self):
        self.assertEqual(self.validate()["status"], "passed")

    def test_absolute_read_paths_are_valid(self):
        for i, name in enumerate(REQUIRED):
            absolute = str(self.output / "workspace" / name)
            self.records[0]["message"]["Message"]["tool_calls"][i]["arguments"]["path"] = absolute
            self.records[1]["message"]["Message"]["tool_results"][i]["data"]["path"] = absolute
        self.assertEqual(self.validate()["status"], "passed")

    def test_recovered_tool_error_does_not_hide_successful_reads(self):
        self.records.insert(0, transcript_message({"role": "tool", "tool_results": [
            {"call_id": "failed-read", "name": "read", "data": None, "error": {"message": "missing file"}},
        ]}))
        self.records.insert(0, transcript_message({"role": "assistant", "tool_calls": [
            {"id": "failed-read", "name": "read", "arguments": {"path": "missing.txt"}},
        ]}))
        self.result.update(model_calls=3, tool_calls=4)
        result = self.validate()
        self.assertEqual(result["status"], "passed")
        self.assertEqual(result["tool_errors"], 1)

    def test_separate_read_ranges_can_cover_one_file(self):
        calls = self.records[0]["message"]["Message"]["tool_calls"]
        results = self.records[1]["message"]["Message"]["tool_results"]
        remainder = copy.deepcopy(results[0])
        remainder["call_id"] = "remaining-lines"
        lines = remainder["data"]["text"].splitlines(keepends=True)
        remainder["data"].update(start_line=2, text="".join(lines[1:]))
        calls[0]["arguments"]["end_line"] = 1
        results[0]["data"].update(end_line=1, next_line=2, text=lines[0])
        calls.append({"id": "remaining-lines", "name": "read", "arguments": {"path": REQUIRED[0], "start_line": 2}})
        results.append(remainder)
        self.result["tool_calls"] = 4
        self.assertEqual(self.validate()["status"], "passed")

    def test_invalid_tool_evidence(self):
        original = copy.deepcopy(self.records)
        for case in ("missing", "duplicate result", "duplicate call", "wrong id", "wrong name", "wrong text", "partial", "unexpected tool"):
            with self.subTest(case=case):
                self.records = copy.deepcopy(original)
                calls = self.records[0]["message"]["Message"]["tool_calls"]
                results = self.records[1]["message"]["Message"]["tool_results"]
                if case == "missing":
                    results.pop()
                elif case == "duplicate result":
                    results.append(copy.deepcopy(results[0]))
                elif case == "duplicate call":
                    calls.append(copy.deepcopy(calls[0]))
                elif case == "wrong id":
                    results[0]["call_id"] = "unissued-call"
                elif case == "wrong name":
                    results[0]["name"] = "search"
                elif case == "wrong text":
                    results[0]["data"]["text"] = "1: invented content\n"
                elif case == "partial":
                    calls[0]["arguments"]["end_line"] = 1
                    data = results[0]["data"]
                    data.update(text=data["text"].splitlines()[0] + "\n", end_line=1, next_line=2)
                else:
                    calls[0]["name"] = results[0]["name"] = "bash"
                with self.assertRaises(ValueError):
                    self.validate()

    def test_invalid_final_result(self):
        original = self.result.copy()
        for update in ({"error": "request failed"}, {"stop_reason": "output_limit"},
                       {"model_calls": 0}, {"tool_calls": 0}, {"tool_calls": 4}, {"text": "different final text"}):
            with self.subTest(update=update):
                self.result = original | update
                with self.assertRaises(ValueError):
                    self.validate()

    def test_missing_report_fact_or_file_reference(self):
        for missing in ("stock_test.go", "Available(2, 5) = 0"):
            with self.subTest(missing=missing):
                text = REPORT.replace(missing, "omitted")
                self.result["text"] = text
                self.records[-1]["message"]["Message"]["text"] = text
                with self.assertRaises(ValueError):
                    self.validate()

    def test_workspace_addition_deletion_and_change(self):
        workspace = self.output / "workspace"
        target = workspace / "stock.go"
        original = target.read_bytes()
        for case in ("addition", "deletion", "change"):
            with self.subTest(case=case):
                target.write_bytes(original)
                if case == "addition":
                    (workspace / "unexpected.txt").write_text("unexpected")
                elif case == "deletion":
                    target.unlink()
                else:
                    target.write_text("modified")
                with self.assertRaises(ValueError):
                    self.validate()
                (workspace / "unexpected.txt").unlink(missing_ok=True)

    def test_missing_and_malformed_transcripts(self):
        (self.output / "result.json").write_text(json.dumps(self.result))
        with self.assertRaises(ValueError):
            demo.validate(self.output)
        write_evidence(self.output, self.records, self.result)
        transcript = next((self.output / "transcripts").rglob("*.jsonl"))
        transcript.write_text("not json\n")
        with self.assertRaises(ValueError):
            demo.validate(self.output)


class RunnerTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.output = Path(self.temp.name) / "run"

    def test_live_gate_precedes_files_and_subprocesses(self):
        env = os.environ.copy()
        env.pop("ZENLOOP_LIVE_TESTS", None)
        result = subprocess.run(
            [sys.executable, str(ROOT / "code/examples/deployment/repository_demo.py"), "--zlc", "/does-not-exist",
             "--model", "fixture-model", "--output", str(self.output)],
            env=env, capture_output=True, text=True, timeout=10,
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("ZENLOOP_LIVE_TESTS", result.stderr)
        self.assertFalse(self.output.exists())

    def test_existing_output_is_preserved(self):
        self.output.mkdir()
        marker = self.output / "keep"
        marker.write_text("original")
        with self.assertRaises((ValueError, FileExistsError)):
            demo.prepare(self.output, "fixture-model")
        self.assertEqual(marker.read_text(), "original")
        self.assertFalse((self.output / "workspace").exists())

    def test_live_workspace_explicitly_selects_keychain_and_read_tools(self):
        workspace = demo.prepare(self.output, "chosen-model")
        config = json.loads((workspace / ".zenloop/config.yaml").read_text())
        self.assertEqual(config["session"]["clients"]["anthropic"]["connection"]["credential"], {"source": "keychain"})
        self.assertEqual(config["defaults"]["model"]["id"], "chosen-model")
        self.assertEqual(set(config["defaults"]["tools"]), {"read", "glob", "search"})
        self.assertEqual(config["defaults"]["skills"], [])
        self.assertEqual(config["defaults"]["subagents"], [])
        self.assertNotIn("proxy", config["session"])

    def test_failed_or_timed_out_cli_retains_failure_record(self):
        for case in ("auth failure", "run failure", "timeout"):
            with self.subTest(case=case):
                binary = Path(self.temp.name) / f"fake-{case}"
                behavior = "raise SystemExit(3)" if case != "timeout" else "import time; time.sleep(30)"
                script = f"#!{sys.executable}\nimport sys\n"
                if case != "auth failure":
                    script += (
                        "if sys.argv[1] == 'auth':\n"
                        "    print('[{\"provider\":\"anthropic\",\"source\":\"keychain\",\"state\":\"present\"}]')\n"
                        "    raise SystemExit(0)\n"
                    )
                binary.write_text(script + behavior + "\n")
                binary.chmod(0o700)
                output = Path(self.temp.name) / case
                with self.assertRaises(ValueError):
                    demo.run_demo(binary, "fixture-model", output, 1 if case == "timeout" else 5)
                self.assertEqual(json.loads((output / "validation.json").read_text())["status"], "failed")
                self.assertFalse((output / "report.md").exists())
                if case != "auth failure":
                    self.assertEqual(json.loads((output / "auth-status.json").read_text())[0]["state"], "present")

    def test_missing_keychain_entry_prevents_model_run(self):
        marker = Path(self.temp.name) / "run-was-called"
        binary = Path(self.temp.name) / "missing-key"
        binary.write_text(
            f"#!{sys.executable}\nimport sys\nfrom pathlib import Path\n"
            "if sys.argv[1] == 'auth':\n"
            "    print('[{\"provider\":\"anthropic\",\"source\":\"keychain\",\"state\":\"missing\"}]')\n"
            "else:\n"
            f"    Path({str(marker)!r}).touch()\n"
        )
        binary.chmod(0o700)
        with self.assertRaisesRegex(ValueError, "keychain"):
            demo.run_demo(binary, "fixture-model", self.output, 5)
        self.assertFalse(marker.exists())
        self.assertEqual(json.loads((self.output / "validation.json").read_text())["status"], "failed")


class NativeCLIIntegrationTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.temp.cleanup)
        cls.binary = Path(cls.temp.name) / "zlc"
        subprocess.run(
            ["go", "build", "-tags", "zenloop_anthropic", "-o", str(cls.binary), "./code/cmd/zlc"],
            cwd=ROOT, check=True, capture_output=True, text=True, timeout=180,
        )

    def test_real_cli_reads_fixture_and_replays_results(self):
        requests = []
        failures = []
        case = self

        class Provider(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def do_POST(self):
                try:
                    body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                    case.assertEqual(self.path, "/v1/messages")
                    case.assertEqual(self.headers.get("Authorization"), "Bearer demo-sentinel")
                    case.assertEqual(body["model"], "fixture-model")
                    case.assertEqual({item["name"] for item in body["tools"]}, {"read", "glob", "search"})
                    case.assertTrue(body.get("system"))
                    case.assertEqual(body["messages"][0]["role"], "user")
                    case.assertIn("report", json.dumps(body["messages"][0]).lower())
                    requests.append(body)
                    if len(requests) == 1:
                        content = [{"type": "tool_use", "id": f"native-{i}", "name": "read", "input": {"path": name}}
                                   for i, name in enumerate(REQUIRED)]
                        reason = "tool_use"
                    else:
                        case.assertEqual(len(requests), 2, "unexpected model request")
                        results = [block for message in body["messages"] for block in message["content"]
                                   if block["type"] == "tool_result"]
                        case.assertEqual(len(results), 3)
                        case.assertEqual({r["tool_use_id"] for r in results}, {f"native-{i}" for i in range(3)})
                        for result in results:
                            i = int(result["tool_use_id"].removeprefix("native-"))
                            envelope = json.loads(result["content"][0]["text"])
                            case.assertFalse(result["is_error"])
                            case.assertIsNone(envelope["error"])
                            case.assertEqual(envelope["data"], read_data(REQUIRED[i]))
                        content, reason = [{"type": "text", "text": REPORT}], "end_turn"
                    payload = {"id": f"response-{len(requests)}", "type": "message", "role": "assistant",
                               "model": "fixture-model", "content": content, "stop_reason": reason,
                               "usage": {"input_tokens": 50, "output_tokens": 20}}
                    status = 200
                except Exception as error:
                    failures.append(str(error))
                    payload, status = {"error": {"type": "invalid_request_error", "message": "fixture assertion failed"}}, 400
                data = json.dumps(payload).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Provider)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        artifact_path = os.environ.get("ZENLOOP_DEMO_TEST_OUTPUT")
        output = Path(artifact_path).resolve() if artifact_path else Path(self.temp.name) / "native-run"
        demo.prepare(output, "fixture-model", source="env", base_url=f"http://127.0.0.1:{server.server_port}")
        env = os.environ | {"ZENLOOP_DEMO_TEST_KEY": "demo-sentinel"}
        digest = hashlib.sha256()
        with self.binary.open("rb") as binary:
            for block in iter(lambda: binary.read(65536), b""):
                digest.update(block)
        demo.write_json(output / "run.json", {
            "mode": "deterministic-native-http", "credential_source": "env-sentinel",
            "provider": "anthropic", "model": "fixture-model", "cli_sha256": digest.hexdigest(),
        })
        validation = {"status": "failed"}
        started = time.monotonic()
        try:
            with (output / "result.json").open("w") as stdout, (output / "stderr.log").open("w") as stderr:
                completed = subprocess.run(
                    demo.command(self.binary, output), input=demo.PROMPT, env=env,
                    stdout=stdout, stderr=stderr, text=True, timeout=30,
                )
            diagnostic = (output / "stderr.log").read_text()
            self.assertEqual(failures, [], diagnostic)
            self.assertEqual(completed.returncode, 0, diagnostic)
            self.assertEqual(len(requests), 2)
            validation = demo.validate(output)
            self.assertEqual(validation["status"], "passed")
            (output / "report.md").write_text(json.loads((output / "result.json").read_text())["text"])
        except Exception as error:
            validation = {"status": "failed", "error": str(error)}
            raise
        finally:
            validation["elapsed_seconds"] = round(time.monotonic() - started, 3)
            demo.write_json(output / "validation.json", validation)


if __name__ == "__main__":
    unittest.main()
