"""Invocation-scoped tools supplied by Zenloop's host."""
import json
import os
import socket

_LIMIT = int(os.environ.get("ZENLOOP_FRAME_LIMIT", 8 * 1024 * 1024))

class ToolError(Exception):
    """A tool failed; data contains optional structured partial output."""
    def __init__(self, message, data=None, content=None):
        super().__init__(message)
        self.data = data
        self.content = content

class _Tools:
    def _request(self, value, full=False):
        request = json.dumps(value, ensure_ascii=False).encode() + b"\n"
        if len(request) > _LIMIT:
            raise ToolError("tool request is too large")
        endpoint = os.environ["ZENLOOP_TOOL_SOCKET"]
        if os.environ.get("ZENLOOP_TOOL_NETWORK") == "tcp4":
            connection = socket.create_connection(("127.0.0.1", int(endpoint.rsplit(":", 1)[1])))
        else:
            connection = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            connection.connect(endpoint)
        with connection:
            connection.sendall(request)
            with connection.makefile("rb") as reader:
                response = reader.readline(_LIMIT + 1)
        if not response or len(response) > _LIMIT:
            raise ToolError("invalid tool response")
        result = json.loads(response)
        if result.get("error"):
            raise ToolError(result["error"]["message"], result.get("data"), result.get("content"))
        return {"data": result.get("data"), "content": result.get("content")} if full else result.get("data")

    def emit_image(self, part):
        """Explicitly forward an image content part to the model."""
        return self._request({"type": "emit_image", "content": [part]})

    def list(self):
        return self._request({"type": "list"})

    def describe(self, name):
        return self._request({"type": "describe", "name": name})

    def call_result(self, name, arguments):
        return self._request({"type": "call", "name": name, "arguments": arguments}, full=True)

    def call(self, name, arguments):
        return self._request({"type": "call", "name": name, "arguments": arguments})

tools = _Tools()
