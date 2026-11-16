"""Verify the experiment observer forwards native traffic and fails closed."""

import http.server
import json
from pathlib import Path
import tempfile
import threading
import unittest
import urllib.error
import urllib.request

from audit import AuditRelay, MODEL, check_request


class AuditTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.records = []
        self.mode = "json"
        self.release = threading.Event()
        self.started = threading.Event()
        owner = self

        class Upstream(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def do_POST(self):
                raw = self.rfile.read(int(self.headers["Content-Length"]))
                owner.records.append((raw, self.headers.get("x-api-key")))
                if owner.mode == "blocked":
                    owner.started.set()
                    owner.release.wait(5)
                model = "wrong-model" if owner.mode == "mismatch" else MODEL
                message = {"id": "native", "type": "message", "model": model,
                           "content": [], "usage": {"input_tokens": 3, "output_tokens": 2}}
                if owner.mode == "missing-model":
                    del message["model"]
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream" if owner.mode.startswith("sse") else "application/json")
                self.end_headers()
                if owner.mode.startswith("sse"):
                    self.wfile.write(b"data: " + json.dumps({"type": "message_start", "message": message}).encode() + b"\n\n")
                    if owner.mode == "sse":
                        self.wfile.write(b'data: {"type":"message_stop"}\n\n')
                else:
                    self.wfile.write(json.dumps(message).encode())

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Upstream)
        self.thread = threading.Thread(target=self.server.serve_forever)
        self.thread.start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.thread.join)
        self.addCleanup(self.server.shutdown)

    def relay(self):
        return AuditRelay(Path(self.temp.name) / "requests.jsonl",
                          upstream="http://127.0.0.1:" + str(self.server.server_port), bind="127.0.0.1")

    def request(self, relay, **updates):
        body = {"model": MODEL, "max_tokens": 8192, "messages": [{"role": "user", "content": "task"}]}
        body.update(updates)
        raw = json.dumps(body, ensure_ascii=False).encode()
        req = urllib.request.Request("http://127.0.0.1:" + str(relay.server.server_port) + "/v1/messages",
                                     data=raw, headers={"x-api-key": "synthetic-private-key"})
        with urllib.request.urlopen(req, timeout=10) as result:
            result.read()
        return raw

    def test_native_json_and_complete_sse_forward_with_model_evidence(self):
        for mode in ("json", "sse"):
            with self.subTest(mode=mode), self.relay() as relay:
                self.mode = mode
                raw = self.request(relay, messages=[{"role": "user", "content": "Unicode ✓"}])
                self.assertEqual(self.records[-1], (raw, "synthetic-private-key"))
                self.assertTrue(relay.summary()["qualified"])
                self.assertEqual(relay.summary()["request_body_bytes"], len(raw))
                message = {"id": "native", "type": "message", "model": MODEL,
                           "content": [], "usage": {"input_tokens": 3, "output_tokens": 2}}
                expected = (b"data: " + json.dumps({"type": "message_start", "message": message}).encode()
                            + b'\n\ndata: {"type":"message_stop"}\n\n') if mode == "sse" else json.dumps(message).encode()
                self.assertEqual(relay.summary()["response_body_bytes"], len(expected))
                self.assertEqual(relay.summary()["observed_models"], [MODEL])
        self.assertNotIn("synthetic-private-key", (Path(self.temp.name) / "requests.jsonl").read_text())

    def test_every_request_checks_model_output_limit_and_thinking_before_forwarding(self):
        for update in ({"model": "wrong"}, {"max_tokens": 1}, {"thinking": {"type": "enabled"}}):
            with self.subTest(update=update), self.relay() as relay:
                self.request(relay)
                before = len(self.records)
                with self.assertRaises(urllib.error.HTTPError):
                    self.request(relay, **update)
                self.assertEqual(len(self.records), before)
                self.assertFalse(relay.summary()["qualified"])

    def test_missing_final_event_or_response_model_mismatch_cannot_qualify(self):
        for mode in ("sse-incomplete", "mismatch", "missing-model"):
            with self.subTest(mode=mode), self.relay() as relay:
                self.mode = mode
                self.request(relay)
                self.assertFalse(relay.summary()["qualified"])

    def test_inflight_request_cannot_be_omitted_from_audit(self):
        with self.relay() as relay:
            self.request(relay)
            self.mode = "blocked"
            failures = []

            def request():
                try:
                    self.request(relay)
                except Exception as exc:
                    failures.append(exc)

            thread = threading.Thread(target=request)
            thread.start()
            try:
                self.assertTrue(self.started.wait(5))
                self.assertFalse(relay.summary()["qualified"])
            finally:
                self.release.set()
                thread.join(10)
            self.assertFalse(thread.is_alive())
            self.assertEqual(failures, [])
            self.assertTrue(relay.summary()["qualified"])

    def test_invalid_route_and_malformed_objects_are_rejected(self):
        for path, body in (("/admin", {}), ("/v1/messages", []),
                           ("/v1/messages", {"model": MODEL, "max_tokens": 8192, "thinking": "yes"})):
            with self.subTest(path=path, body=body), self.assertRaises(ValueError):
                check_request(path, body)


if __name__ == "__main__":
    unittest.main()
