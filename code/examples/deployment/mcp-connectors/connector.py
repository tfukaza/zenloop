"""Read one configured repository through Agentgateway over stdio MCP."""

import http.client
import json
import os
import ssl
import sys
from urllib.parse import urlsplit


def repository():
    url = urlsplit(os.environ["GITHUB_GATEWAY_URL"])
    connection = http.client.HTTPSConnection(url.hostname, url.port, timeout=10, context=ssl.create_default_context())
    try:
        connection.request("GET", url.path, headers={"Authorization": "Bearer " + os.environ["ZENLOOP_MCP_GATEWAY_TOKEN"]})
        response = connection.getresponse()
        if response.status != 200:
            raise ValueError("gateway rejected repository lookup")
        body = response.read((1 << 20) + 1)
        if len(body) > 1 << 20:
            raise ValueError("repository response exceeds size limit")
        metadata = json.loads(body)
        return {"repository": metadata["full_name"], "default_branch": metadata["default_branch"]}
    finally:
        connection.close()


def serve():
    for line in sys.stdin:
        request = json.loads(line)
        if "id" not in request:
            continue
        response = {"jsonrpc": "2.0", "id": request["id"]}
        match request["method"]:
            case "initialize":
                version = request["params"]["protocolVersion"]
                if version not in {"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"}:
                    version = "2025-11-25"
                response["result"] = {
                    "protocolVersion": version,
                    "serverInfo": {"name": "repository-metadata", "version": "1"},
                    "capabilities": {"tools": {}},
                }
            case "tools/list":
                response["result"] = {"tools": [{
                    "name": "repository",
                    "description": "Read the configured GitHub repository and default branch.",
                    "inputSchema": {"type": "object", "additionalProperties": False},
                    "annotations": {"readOnlyHint": True},
                }]}
            case "tools/call" if request["params"]["name"] == "repository":
                try:
                    content = {"type": "text", "text": json.dumps(repository())}
                    response["result"] = {"content": [content]}
                except (OSError, ValueError, KeyError, TypeError, http.client.HTTPException):
                    response["result"] = {"isError": True, "content": [{"type": "text", "text": "Repository lookup failed."}]}
            case _:
                response["error"] = {"code": -32601, "message": "Method not found"}
        print(json.dumps(response), flush=True)


if __name__ == "__main__":
    serve()
