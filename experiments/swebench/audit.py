"""Observe native Anthropic traffic without storing or injecting credentials.

The workload still receives its tier 2 API key. This relay exists only to verify
the model and generation settings used by the experiment, not to hide secrets.
"""

import hashlib
import http.client
import http.server
import json
import threading
from urllib.parse import urlsplit

MODEL = "claude-sonnet-4-5-20250929"
MAX_OUTPUT = 8192


def check_request(path, body):
    route = urlsplit(path).path
    if route not in ("/v1/messages", "/v1/messages/count_tokens"):
        raise ValueError("unexpected Anthropic API route")
    if not isinstance(body, dict) or body.get("model") != MODEL:
        raise ValueError("model differs from the pinned snapshot")
    if route == "/v1/messages":
        if body.get("max_tokens") != MAX_OUTPUT:
            raise ValueError("max_tokens must be 8192")
        thinking = body.get("thinking", {})
        if not isinstance(thinking, dict) or thinking.get("type", "disabled") != "disabled":
            raise ValueError("extended thinking must be disabled")
    return route


class AuditRelay:
    """A bounded-lifetime HTTP server forwarding only native Messages routes."""

    def __init__(self, path, *, upstream="https://api.anthropic.com", bind="0.0.0.0"):
        self.path, self.upstream = path, urlsplit(upstream)
        self.records = []
        self.lock = threading.Lock()
        owner = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def do_POST(self):
                owner.forward(self)

        self.server = http.server.ThreadingHTTPServer((bind, 0), Handler)
        self.server.daemon_threads = True
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)

    @property
    def endpoint(self):
        return "http://host.docker.internal:" + str(self.server.server_port)

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *_args):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join()

    def append(self, record):
        with self.lock:
            record["finished"] = True
            with self.path.open("a", encoding="utf-8") as stream:
                stream.write(json.dumps(record) + "\n")

    def forward(self, handler):
        record = {"path": urlsplit(handler.path).path, "valid": False, "finished": False,
                  "request_body_bytes": 0, "response_body_bytes": 0}
        with self.lock:
            self.records.append(record)
        connection = None
        sent = False
        try:
            length = int(handler.headers.get("Content-Length", "0"))
            if length <= 0:
                raise ValueError("request needs a positive Content-Length")
            handler.connection.settimeout(125)
            raw = handler.rfile.read(length)
            body = json.loads(raw)
            route = check_request(handler.path, body)
            record.update(model=body["model"], generation=route == "/v1/messages",
                          request_sha256=hashlib.sha256(raw).hexdigest(),
                          max_tokens=body.get("max_tokens"), thinking=body.get("thinking"))
            factory = (http.client.HTTPSConnection if self.upstream.scheme == "https"
                       else http.client.HTTPConnection)
            connection = factory(self.upstream.hostname, self.upstream.port, timeout=120)
            excluded = {"host", "connection", "transfer-encoding", "accept-encoding"}
            headers = {k: v for k, v in handler.headers.items() if k.lower() not in excluded}
            headers["Accept-Encoding"] = "identity"
            connection.request("POST", handler.path, body=raw, headers=headers)
            record["request_body_bytes"] = len(raw)
            response = connection.getresponse()
            record["http_status"] = response.status
            handler.send_response(response.status)
            for name, value in response.getheaders():
                if name.lower() not in ("transfer-encoding", "connection", "content-length"):
                    handler.send_header(name, value)
            handler.send_header("Connection", "close")
            handler.end_headers()
            sent = True
            if "text/event-stream" in response.getheader("Content-Type", ""):
                for line in response:
                    handler.wfile.write(line)
                    record["response_body_bytes"] += len(line)
                    handler.wfile.flush()
                    if line.startswith(b"data:") and line[5:].strip() != b"[DONE]":
                        self.observe(record, json.loads(line[5:]))
                if record["generation"] and not record.get("message_stop"):
                    raise ValueError("incomplete native response stream")
            else:
                data = response.read()
                handler.wfile.write(data)
                record["response_body_bytes"] += len(data)
                self.observe(record, json.loads(data))
            handler.close_connection = True
            if response.status != 200:
                raise ValueError("provider returned HTTP " + str(response.status))
            if record["generation"] and record.get("response_model") != MODEL:
                raise ValueError("missing or mismatched native response model")
            record["valid"] = True
        except (ValueError, OSError, http.client.HTTPException) as exc:
            record["error"] = str(exc)
            if not sent:
                handler.send_response(502)
                handler.send_header("Content-Type", "application/json")
                handler.end_headers()
                handler.wfile.write(json.dumps({"type": "error", "error": {
                    "type": "api_error", "message": "experiment request audit failed"}}).encode())
        finally:
            if connection is not None:
                connection.close()
            self.append(record)

    @staticmethod
    def observe(record, event):
        if not isinstance(event, dict):
            raise ValueError("invalid provider response")
        message = event.get("message", event)
        if "model" in message:
            record["response_model"] = message["model"]
        usage = event.get("usage", message.get("usage"))
        if usage:
            record.setdefault("usage", {}).update(usage)
        if event.get("type") == "error":
            raise ValueError("provider returned a streaming error")
        if event.get("type") == "message_stop":
            record["message_stop"] = True

    def summary(self):
        with self.lock:
            records = [dict(r) for r in self.records]
        generation = [r for r in records if r.get("generation")]
        return {"qualified": bool(generation) and all(r["valid"] and r["finished"] for r in records),
                "observed_models": sorted({r["response_model"] for r in generation
                                           if r.get("response_model")}),
                "model_calls": len(generation),
                "request_body_bytes": sum(r.get("request_body_bytes", 0) for r in records),
                "response_body_bytes": sum(r.get("response_body_bytes", 0) for r in records),
                "usage": [r.get("usage") for r in generation]}
