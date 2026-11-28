"""Qualification of the Agentgateway and OpenBao connector deployment."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest
import uuid

BUNDLE = Path(__file__).parent.resolve()
sys.path.insert(0, str(BUNDLE.parent))
from agentgateway_demo import certificates, issue_token, PROBE_IMAGE


class GatewayTests(unittest.TestCase):
    @unittest.skipUnless(os.environ.get("ZENLOOP_DOCKER_TESTS") == "1", "set ZENLOOP_DOCKER_TESTS=1")
    def test_scoped_gateway_and_secret_rotation(self):
        with tempfile.TemporaryDirectory(prefix="zenloop-mcp-gateway-") as temp:
            root = Path(temp)
            project = "zenloop-mcp-gateway-" + uuid.uuid4().hex[:12]
            for name in ("gateway", "bootstrap", "rendered", "fixture"):
                (root / name).mkdir(mode=0o700)
            certificates(root)
            for file in ("agentgateway.crt", "agentgateway.key", "jwks.json", "ca.pem"):
                (root / file).rename(root / "gateway" / file)
            for file in ("upstream.crt", "upstream.key"):
                (root / file).rename(root / "fixture" / file)
            (root / "bootstrap" / "bao-ca.pem").write_bytes((root / "gateway" / "ca.pem").read_bytes())

            config = json.loads((BUNDLE / "gateway.example.json").read_text())
            route = config["routes"][0]
            route["policies"]["urlRewrite"]["authority"]["full"] = "upstream"
            backend = route["backends"][0]
            backend["host"] = "upstream:8443"
            backend["policies"]["backendTLS"] = {"hostname": "upstream", "root": "/gateway/ca.pem"}
            (root / "gateway" / "config.json").write_text(json.dumps(config))
            (root / "fixture" / "expected").write_text("synthetic-upstream-v1")
            (root / "fixture" / "upstream.py").write_bytes((BUNDLE / "test_upstream.py").read_bytes())
            override = {
                "services": {
                    "bao": {
                        "image": "openbao/openbao:2.7.0",
                        "entrypoint": ["bao", "server", "-dev", "-dev-listen-address=0.0.0.0:8200"],
                        "environment": {"BAO_ADDR": "http://127.0.0.1:8200", "BAO_DEV_ROOT_TOKEN_ID": "fixture-root-only", "BAO_TOKEN": "fixture-root-only"},
                        "networks": ["secret-store"],
                    },
                    "gateway": {"networks": {"connector": {"aliases": ["agentgateway"]}}},
                    "upstream": {
                        "image": PROBE_IMAGE,
                        "user": f"{os.getuid()}:{os.getgid()}",
                        "command": ["python3", "/fixture/upstream.py"],
                        "volumes": [f"{root / 'fixture'}:/fixture"],
                        "networks": ["upstream"],
                    },
                    "probe": {
                        "image": PROBE_IMAGE,
                        "user": f"{os.getuid()}:{os.getgid()}",
                        "entrypoint": ["python3"],
                        "volumes": [f"{root / 'gateway' / 'ca.pem'}:/ca.pem:ro"],
                        "environment": {"SSL_CERT_FILE": "/ca.pem"},
                        "networks": ["connector"],
                    },
                    "connector": {
                        "build": {"context": str(BUNDLE)},
                        "cap_drop": ["ALL"],
                        "security_opt": ["no-new-privileges:true"],
                        "read_only": True,
                        "volumes": [f"{root / 'gateway' / 'ca.pem'}:/ca.pem:ro"],
                        "environment": {
                            "SSL_CERT_FILE": "/ca.pem",
                            "GITHUB_GATEWAY_URL": "https://agentgateway:8443/github/repos/example/repository",
                        },
                        "networks": ["connector"],
                    },
                },
                "networks": {"connector": {"internal": True}},
            }
            override_path = root / "compose.json"
            override_path.write_text(json.dumps(override))
            env = dict(os.environ, MCP_GATEWAY_UID=str(os.getuid()), MCP_GATEWAY_GID=str(os.getgid()),
                       MCP_GATEWAY_PRIVATE=str(root), MCP_GATEWAY_CONTAINER=project, MCP_BAO_ADDR="http://bao:8200")

            def compose(*args, stdin=None, check=True, jwt=None):
                command_env = env if jwt is None else dict(env, ZENLOOP_MCP_GATEWAY_TOKEN=jwt)
                return subprocess.run(
                    ["docker", "compose", "-p", project, "-f", str(BUNDLE / "compose.yaml"), "-f", str(override_path), *args],
                    env=command_env, input=stdin, capture_output=True, check=check, text=True, timeout=50,
                )

            def bao(*args, stdin=None):
                return compose("exec", "-T", "bao", "bao", *args, stdin=stdin).stdout.strip()

            def wait_until(probe, description):
                deadline = time.monotonic() + 40
                while time.monotonic() < deadline:
                    if probe():
                        return
                    time.sleep(0.2)
                self.fail(description)

            def cas(secret, version=None):
                args = ["kv", "put"]
                if version is not None:
                    args.append("-cas=" + str(version))
                bao(*args, "secret/zenloop/mcp/github-repository", "-", stdin=json.dumps({"token": secret}))

            issuer, audience = "https://issuer.example.com", "zenloop-mcp-gateway"

            def token(**claims):
                return issue_token(root, **{"iss": issuer, "aud": audience, "sub": "zenloop-github-repository", **claims})

            def mcp_call(jwt):
                request = {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "repository", "arguments": {}}}
                output = compose("run", "--rm", "-T", "-e", "ZENLOOP_MCP_GATEWAY_TOKEN", "connector",
                                 stdin=json.dumps(request) + "\n", jwt=jwt).stdout
                self.assertNotIn(jwt, output)
                for secret in ("synthetic-upstream-v1", "synthetic-upstream-v2"):
                    self.assertNotIn(secret, output)
                return json.loads(output)["result"]

            def probe(jwt, *, suffix="", method="GET", waiting=False):
                source = """
import http.client, json, os
c = http.client.HTTPSConnection('agentgateway', 8443, timeout=2)
c.request(os.environ['PROBE_METHOD'], '/github/repos/example/repository' + os.environ['PROBE_SUFFIX'],
          headers={'Authorization': 'Bearer ' + os.environ['ZENLOOP_MCP_GATEWAY_TOKEN']})
r = c.getresponse()
print(json.dumps([r.status, r.getheader('location')]))
"""
                result = compose("run", "--rm", "-T", "-e", "ZENLOOP_MCP_GATEWAY_TOKEN", "-e", "PROBE_SUFFIX=" + suffix,
                                 "-e", "PROBE_METHOD=" + method, "probe", "-c", source, check=False, jwt=jwt)
                if result.returncode != 0:
                    if waiting:
                        return None
                    self.fail(result.stderr)
                return json.loads(result.stdout)

            def upstream_calls():
                file = root / "fixture" / "calls.jsonl"
                return [json.loads(line) for line in file.read_text().splitlines()] if file.exists() else []

            try:
                compose("build", "connector")
                compose("up", "-d", "bao", "upstream")
                wait_until(lambda: compose("exec", "-T", "bao", "bao", "status", check=False).returncode == 0,
                           "OpenBao failed to start")
                bao("auth", "enable", "approle")
                bao("policy", "write", "zenloop-mcp-github", "-", stdin=(BUNDLE / "openbao-policy.hcl").read_text())
                cas("synthetic-upstream-v1")
                bao("write", "auth/approle/role/zenloop-mcp-github", "token_policies=zenloop-mcp-github",
                    "secret_id_num_uses=1", "token_ttl=30m")
                role = "auth/approle/role/zenloop-mcp-github"
                (root / "bootstrap" / "role-id").write_text(bao("read", "-field=role_id", role + "/role-id"))
                (root / "bootstrap" / "wrapped-secret-id").write_text(bao("write", "-f", "-wrap-ttl=5m", "-field=wrapping_token", role + "/secret-id"))
                compose("up", "-d", "bao-agent")
                rendered = root / "rendered" / "github-token"
                wait_until(lambda: rendered.exists() and rendered.read_text() == "synthetic-upstream-v1", "OpenBao Agent failed to render")
                self.assertEqual(rendered.stat().st_mode & 0o777, 0o600)
                compose("up", "-d", "gateway")
                wait_until(lambda: probe(token(sub="another-connector"), waiting=True) == [403, None], "gateway failed to deny other connector")
                self.assertIn(probe(token(aud="other-gateway"))[0], {401, 403})
                self.assertIn(probe(token(exp=int(time.time()) - 300))[0], {401, 403})
                self.assertIn(probe(token(), method="POST")[0], {403, 404, 405})
                self.assertIn(probe(token(), suffix="?other_repository=1")[0], {403, 404})
                self.assertIn(probe(token(), suffix="/other")[0], {403, 404})
                self.assertEqual(upstream_calls(), [])

                ok = mcp_call(token())
                self.assertEqual(json.loads(ok["content"][0]["text"]), {"repository": "example/repository", "default_branch": "main"})
                self.assertEqual(upstream_calls(), [{"token": "current", "path": "/repos/example/repository"}])

                (root / "fixture" / "redirect").touch()
                self.assertEqual(probe(token()), [302, None])
                self.assertTrue(mcp_call(token())["isError"])
                (root / "fixture" / "redirect").unlink()
                self.assertEqual(len(upstream_calls()), 3)

                cas("synthetic-upstream-v2", version=1)
                wait_until(lambda: rendered.read_text() == "synthetic-upstream-v2", "OpenBao Agent failed to rotate secret")
                (root / "fixture" / "expected").write_text("synthetic-upstream-v2")
                compose("restart", "gateway")
                wait_until(lambda: probe(token(), waiting=True) == [200, None], "gateway did not adopt the rotated credential")
                self.assertEqual(upstream_calls()[-1], {"token": "current", "path": "/repos/example/repository"})
            except subprocess.CalledProcessError as error:
                print(error.stderr, file=sys.stderr)
                raise
            except BaseException:
                print(compose("ps", "-a", check=False).stdout, file=sys.stderr)
                raise
            finally:
                compose("down", "--volumes", "--remove-orphans", "--rmi", "local")


if __name__ == "__main__":
    unittest.main()
