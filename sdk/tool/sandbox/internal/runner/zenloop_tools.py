"""Invocation-scoped tools supplied by Zenloop's host."""
import json
import os
import socket

_LIMIT = 8 * 1024 * 1024

class ToolError(Exception):
    """A tool failed; data contains optional structured partial output."""
    def __init__(self, message, data=None):
        super().__init__(message)
        self.data = data

class _Tools:
    def _request(self, value):
        request = json.dumps(value, ensure_ascii=False).encode() + b"\n"
        if len(request) > _LIMIT:
            raise ToolError("tool request is too large")
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as connection:
            connection.connect(os.environ["ZENLOOP_TOOL_SOCKET"])
            connection.sendall(request)
            with connection.makefile("rb") as reader:
                response = reader.readline(_LIMIT + 1)
        if not response or len(response) > _LIMIT:
            raise ToolError("invalid tool response")
        result = json.loads(response)
        if result.get("error"):
            raise ToolError(result["error"]["message"], result.get("data"))
        return result.get("data")

    def list(self):
        return self._request({"type": "list"})

    def call(self, name, arguments):
        return self._request({"type": "call", "name": name, "arguments": arguments})

tools = _Tools()
