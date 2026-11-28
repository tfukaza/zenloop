"""Synthetic HTTPS service for gateway qualification."""

from http.server import BaseHTTPRequestHandler, HTTPServer
import json
from pathlib import Path
import ssl

FIXTURE = Path("/fixture")


class Upstream(BaseHTTPRequestHandler):
    def do_GET(self):
        valid = self.headers.get("Authorization") == "Bearer " + (FIXTURE / "expected").read_text()
        with (FIXTURE / "calls.jsonl").open("a") as calls:
            calls.write(json.dumps({"token": "current" if valid else "wrong", "path": self.path}) + "\n")
        if not valid:
            self.send_error(401)
            return
        if self.path != "/repos/example/repository":
            self.send_error(404)
            return
        if (FIXTURE / "redirect").exists():
            self.send_response(302)
            self.send_header("Location", "https://disallowed.invalid/other")
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        body = b'{"full_name":"example/repository","default_branch":"main"}'
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_args):
        pass


if __name__ == "__main__":
    server = HTTPServer(("0.0.0.0", 8443), Upstream)
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.load_cert_chain(FIXTURE / "upstream.crt", FIXTURE / "upstream.key")
    server.socket = tls.wrap_socket(server.socket, server_side=True)
    server.serve_forever()
