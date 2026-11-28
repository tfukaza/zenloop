"""Test-only native HTTPS upstream; never use personal credentials with this fixture."""

import argparse
import http.server
import json
from pathlib import Path
import ssl
import threading
import time

FILES = ("README.md", "stock.go", "stock_test.go")
REPORT = ("# Repository report\n\nREADME.md describes the stock library. "
          "stock.go defines Available; stock_test.go checks its behavior. "
          "Available(7, 2) = 5 and Available(2, 5) = 0.\n")
METADATA = {"full_name": "fixture/private", "description": "Synthetic private repository",
            "private": True, "default_branch": "main"}


def read_data(name):
    lines = (Path("/repository") / name).read_text().splitlines()
    return {"path": "/workspace/" + name,
            "text": "".join(f"{i}: {line}\n" for i, line in enumerate(lines, 1)),
            "start_line": 1, "end_line": len(lines), "truncated": False,
            "next_line": None, "next_cursor": None}


def handler(options):
    anthropic = Path(options.anthropic_key_file).read_text().strip()
    github = Path(options.github_token_file).read_text().strip()
    lock = threading.Lock()

    class Provider(http.server.BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass

        def do_POST(self):
            self.respond()

        def do_GET(self):
            self.respond()

        def do_DELETE(self):
            self.respond()

        def respond(self):
            event = {"method": self.command, "path": self.path}
            try:
                payload = self.process()
                status = 200
                mode_file = Path(options.evidence).parent / "mode"
                mode = mode_file.read_text().strip() if mode_file.exists() else ""
                if mode == "reject":
                    status, payload = 401, {"error": {"type": "authentication_error", "message": "synthetic rejection"}}
                elif mode == "timeout":
                    with lock:
                        with Path(options.evidence).open("a") as evidence:
                            evidence.write(json.dumps(dict(event, status="waiting")) + "\n")
                    time.sleep(30)
                elif mode == "redirect":
                    status, payload = 302, {}
            except (AssertionError, ValueError, KeyError, TypeError) as error:
                # Error messages deliberately contain no raw headers, bodies or secrets.
                event["error"] = str(error) if isinstance(error, AssertionError) else type(error).__name__
                status = 400
                payload = {"error": {"type": "invalid_request_error", "message": "fixture assertion failed"}}
            event["status"] = status
            with lock:
                with Path(options.evidence).open("a") as evidence:
                    evidence.write(json.dumps(event) + "\n")
            encoded = json.dumps(payload).encode()
            self.send_response(status)
            if status == 302:
                self.send_header("Location", "https://disallowed.invalid/collect")
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(encoded)))
            self.end_headers()
            try:
                self.wfile.write(encoded)
            except (BrokenPipeError, ConnectionResetError):
                pass

        def process(self):
            if self.path == "/repos/" + options.repository:
                assert self.command == "GET", "unexpected GitHub method"
                assert self.headers.get("Authorization") == "Bearer " + github, "GitHub credential mismatch"
                assert self.headers.get("x-api-key") is None, "Anthropic auth reached GitHub"
                return dict(METADATA, full_name=options.repository)
            assert self.command == "POST", "unexpected method"
            assert self.path in ("/v1/messages", "/v1/messages/count_tokens"), "unexpected upstream path"
            if getattr(options, "anthropic_auth", "x-api-key") == "bearer":
                assert self.headers.get("Authorization") == "Bearer " + anthropic, "native Anthropic credential mismatch"
                assert self.headers.get("x-api-key") is None, "unexpected duplicate Anthropic credential"
            else:
                assert self.headers.get("x-api-key") == anthropic, "Anthropic credential mismatch"
                assert self.headers.get("Authorization") is None, "gateway bearer reached Anthropic"
            assert self.headers.get("anthropic-version"), "missing native protocol header"
            raw = self.rfile.read(int(self.headers["Content-Length"]))
            assert anthropic.encode() not in raw and github.encode() not in raw, "credential reached request body"
            body = json.loads(raw)
            assert body.get("model"), "missing model"
            assert body.get("messages"), "missing messages"
            if self.path.endswith("count_tokens"):
                return {"input_tokens": 137}
            assert body.get("system"), "missing native system prompt"
            tools = {entry["name"] for entry in body.get("tools", [])}
            assert tools in ({"read", "glob", "search"}, {"read", "glob", "search", "github_repository"}), "unexpected tools"
            results = [block for message in body["messages"] for block in message.get("content", [])
                       if isinstance(block, dict) and block.get("type") == "tool_result"]
            if not results:
                content = [{"type": "tool_use", "id": f"read-{i}", "name": "read",
                            "input": {"path": "/workspace/" + name}} for i, name in enumerate(FILES)]
                if "github_repository" in tools:
                    content.append({"type": "tool_use", "id": "github-0", "name": "github_repository", "input": {}})
                reason = "tool_use"
            else:
                expected = {f"read-{i}": read_data(name) for i, name in enumerate(FILES)}
                if "github_repository" in tools:
                    expected["github-0"] = dict(METADATA, full_name=options.repository)
                assert len(results) == len(expected), "unexpected tool-result count"
                assert {result["tool_use_id"] for result in results} == set(expected), "tool correlation mismatch"
                for result in results:
                    assert not result.get("is_error"), "tool execution failed"
                    envelope = json.loads(result["content"][0]["text"])
                    assert envelope.get("error") is None, "tool envelope failed"
                    assert envelope["data"] == expected[result["tool_use_id"]], "tool data mismatch"
                text = REPORT
                if "github_repository" in tools:
                    text += f"GitHub {options.repository} is private; default branch main. Synthetic private repository.\n"
                content, reason = [{"type": "text", "text": text}], "end_turn"
            return {"id": "fixture-response", "type": "message", "role": "assistant",
                    "model": body["model"], "content": content, "stop_reason": reason,
                    "usage": {"input_tokens": 50, "output_tokens": 20}}

    return Provider


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for flag in ("cert", "key", "evidence", "repository", "anthropic-key-file", "github-token-file"):
        parser.add_argument("--" + flag, required=True)
    parser.add_argument("--anthropic-auth", choices=("x-api-key", "bearer"), default="x-api-key")
    parser.add_argument("--port", type=int, default=8443)
    options = parser.parse_args()
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(options.cert, options.key)
    server = http.server.ThreadingHTTPServer(("0.0.0.0", options.port), handler(options))
    server.socket = context.wrap_socket(server.socket, server_side=True)
    server.serve_forever()


if __name__ == "__main__":
    main()
