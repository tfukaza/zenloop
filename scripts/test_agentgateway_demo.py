"""Real Agentgateway qualification; Docker cases are explicitly opt-in."""

import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
import sys
from unittest import mock
import unittest

import repository_demo as repository
import test_repository_demo as fixture


class ValidatorExtensionTests(unittest.TestCase):
    def setUp(self):
        fixture.ValidatorTests.setUp(self)

    def test_explicit_extra_tool_does_not_relax_repository_validation(self):
        self.records[0]["message"]["Message"]["tool_calls"].append(
            {"id": "github-call", "name": "github_repository", "arguments": {}})
        self.records[1]["message"]["Message"]["tool_results"].append(
            {"call_id": "github-call", "name": "github_repository", "data": {"private": True}, "error": None})
        self.result["tool_calls"] = 4
        fixture.write_evidence(self.output, self.records, self.result)
        with self.assertRaises(ValueError):
            repository.validate(self.output)
        self.assertEqual(repository.validate(self.output, extra_tools={"github_repository"})["status"], "passed")
        self.records[1]["message"]["Message"]["tool_results"][0]["data"]["text"] = "invented file contents"
        fixture.write_evidence(self.output, self.records, self.result)
        with self.assertRaises(ValueError):
            repository.validate(self.output, extra_tools={"github_repository"})


class RunnerTests(unittest.TestCase):
    def test_paid_gate_precedes_secret_reads_and_output_creation(self):
        import agentgateway_demo as gateway
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / "run"
            args = [sys.executable, gateway.__file__, "--code-image", "unused", "--example-image", "unused",
                    "--model", "fixture-model", "--anthropic-key-file", "/missing/key", "--github-token-file", "/missing/token",
                    "--github-repository", "fixture/private", "--output", str(output)]
            environment = os.environ.copy()
            environment.pop("ZENLOOP_LIVE_TESTS", None)
            result = subprocess.run(args, env=environment, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("ZENLOOP_LIVE_TESTS", result.stderr)
            self.assertFalse(output.exists())

    def test_output_collision_preserves_existing_data(self):
        import agentgateway_demo as gateway
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            key = root / "key"
            key.write_text("synthetic")
            marker = root / "keep"
            marker.write_text("original")
            with mock.patch.object(gateway.subprocess, "run"), self.assertRaises(FileExistsError):
                gateway.Deployment(root, "unused", "unused", "model", key, key, "fixture/private")
            self.assertEqual(marker.read_text(), "original")

    def test_failure_and_interruption_record_cleanup_outcome(self):
        import agentgateway_demo as gateway
        for failure in (ValueError("synthetic failure"), subprocess.TimeoutExpired("workload", 1), KeyboardInterrupt()):
            with self.subTest(failure=type(failure).__name__), tempfile.TemporaryDirectory() as temp:
                output = Path(temp)
                deployment = mock.MagicMock()
                deployment.closed = False
                deployment.__enter__.return_value = deployment
                deployment.run.side_effect = failure
                def exit_context(*_args):
                    deployment.closed = True
                deployment.__exit__.side_effect = exit_context
                with mock.patch.object(gateway, "Deployment", return_value=deployment):
                    with self.assertRaises(type(failure)):
                        gateway.run_demo("unused", "unused", "model", "key", "key", "fixture/private", output)
                validation = json.loads((output / "validation.json").read_text())
                self.assertEqual(validation["status"], "failed")
                self.assertEqual(validation["cleanup"], "passed")
                deployment.__exit__.assert_called_once()

    def test_staging_removal_failure_retains_recovery_evidence(self):
        import agentgateway_demo as gateway
        with tempfile.TemporaryDirectory() as temp:
            deployment = object.__new__(gateway.Deployment)
            deployment.closed = False
            deployment.output = Path(temp)
            deployment.staging = Path(temp) / "private-staging"
            deployment.project = "synthetic-owned-project"
            deployment.compose = mock.Mock(return_value=subprocess.CompletedProcess([], 0))
            with mock.patch.object(gateway.shutil, "rmtree", side_effect=OSError("synthetic deletion failure")):
                with self.assertRaises(ValueError):
                    deployment.close()
            self.assertFalse(deployment.closed)
            recovery = json.loads((Path(temp) / "cleanup.json").read_text())
            self.assertEqual(recovery["status"], "failed")
            self.assertEqual(recovery["project"], deployment.project)
            self.assertEqual(recovery["compose_file"], str(deployment.staging / "compose.json"))

    def test_cleanup_failure_cannot_publish_success(self):
        import agentgateway_demo as gateway
        with tempfile.TemporaryDirectory() as temp:
            deployment = mock.MagicMock()
            deployment.closed = False
            deployment.run.return_value = {"status": "passed"}
            deployment.__exit__.side_effect = ValueError("cleanup failure")
            with mock.patch.object(gateway, "Deployment", return_value=deployment):
                with self.assertRaises(ValueError):
                    gateway.run_demo("unused", "unused", "model", "key", "key", "fixture/private", Path(temp))
            validation = json.loads((Path(temp) / "validation.json").read_text())
            self.assertEqual(validation["status"], "failed")
            self.assertEqual(validation["cleanup"], "failed")


@unittest.skipUnless(os.environ.get("ZENLOOP_DOCKER_TESTS") == "1", "set ZENLOOP_DOCKER_TESTS=1")
class GatewayTests(unittest.TestCase):
    def setUp(self):
        import agentgateway_demo as gateway
        self.gateway = gateway
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.anthropic = self.root / "anthropic"
        self.github = self.root / "github"
        self.anthropic.write_text("synthetic-anthropic-key")
        self.github.write_text("synthetic-github-key")
        self.code_image = os.environ.get("ZENLOOP_CODE_IMAGE", "zenloop-code:demo")
        self.example_image = os.environ.get("ZENLOOP_GATEWAY_EXAMPLE_IMAGE", "zenloop-deployment-example:demo")
        self.deployment = gateway.Deployment(self.root / "run", self.code_image, self.example_image,
                                            "fixture-model", self.anthropic, self.github, "fixture/private",
                                            fixture=True)
        self.addCleanup(self.deployment.close)

    def events(self):
        path = self.deployment.output / "upstream/requests.jsonl"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def probe(self, script):
        result = self.deployment.compose("run", "--rm", "--no-deps", "-T", "probe", "-",
                                         input=script, timeout=45)
        self.assertEqual(result.returncode, 0, result.stderr)
        return json.loads(result.stdout)

    def test_native_report_count_and_github_tool(self):
        self.deployment.start()
        evidence = self.deployment.run()
        self.assertEqual(evidence['count']['tokens'], 137)
        report = json.loads((self.deployment.output / 'combined/result.json').read_text())['text']
        for fact in ('fixture/private', 'private', 'main'):
            self.assertIn(fact, report)
        events = self.events()
        self.assertTrue(events, "upstream never received requests")
        self.assertTrue(all(event["status"] == 200 for event in events), events)
        self.assertEqual(sum(event["path"] == "/v1/messages" for event in events), 4)
        self.assertEqual(sum(event["path"] == "/v1/messages/count_tokens" for event in events), 1)
        self.assertEqual(sum(event["path"] == "/repos/fixture/private" for event in events), 1)
        for path in self.deployment.output.rglob("*"):
            if path.is_file():
                raw = path.read_bytes()
                self.assertNotIn(self.anthropic.read_bytes(), raw, str(path))
                self.assertNotIn(self.github.read_bytes(), raw, str(path))
        self.deployment.close()
        state = subprocess.run(["docker", "ps", "-aq", "--filter", "label=com.docker.compose.project=" + self.deployment.project], capture_output=True, text=True, timeout=15)
        self.assertEqual(state.stdout.strip(), "", state.stderr)

    def test_authentication_and_route_rejections_never_reach_upstream(self):
        self.deployment.start()
        before = len(self.events())
        tokens = [self.gateway.issue_token(self.deployment.staging, **claims) for claims in
                  ({"iss": "wrong"}, {"aud": "wrong"}, {"sub": "wrong"}, {"exp": int(time.time()) - 300})]
        result = self.probe("tokens=" + repr(tokens) + "\n" + '''
import http.client,json,os,ssl
ctx=ssl.create_default_context(cafile=os.environ['SSL_CERT_FILE'])
token=os.environ['ZENLOOP_PROXY_TOKEN']
def request(method,path,auth,extra=None):
    c=http.client.HTTPSConnection('agentgateway',8443,context=ctx,timeout=8)
    headers={'Authorization':'Bearer '+auth} if auth else {}
    headers.update(extra or {})
    c.request(method,path,body='{}',headers=headers)
    r=c.getresponse(); r.read(); c.close(); return r.status
cases=[('GET','/github/repos/fixture/private',''),
       ('GET','/github/repos/fixture/private','invalid.signature.token'),
       ('GET','/github/repos/fixture/private?access_token='+token,''),
       ('DELETE','/github/repos/fixture/private',token),
       ('GET','/github/repos/fixture/other',token),
       ('GET','/github/repos/fixture/private?extra=1',token),
       ('POST','/anthropic/v1/../messages',token),
       ('POST','/anthropic/v1/messages%2f..%2fadmin',token),
       ('CONNECT','api.anthropic.com:443',token)]
cases += [('GET','/github/repos/fixture/private',bad) for bad in tokens]
cases += [('GET','/github/repos/fixture/private','',{'Cookie':'access_token='+token}),
          ('GET','/github/repos/fixture/private',token,{'Host':'evil.invalid'})]
negative=[request(*case) for case in cases]
positive=request('GET','/github/repos/fixture/private',token)
spoof=request('GET','/github/repos/fixture/private',token,{'x-api-key':'spoof','x-goog-api-key':'spoof','x-forwarded-host':'evil.invalid','x-envoy-original-dst-host':'evil.invalid'})
print(json.dumps({'negative':negative,'positive':positive,'spoof':spoof}))
''')
        self.assertTrue(all(status >= 400 for status in result["negative"]), result)
        self.assertEqual(result["positive"], 200, result)
        self.assertEqual(result["spoof"], 200, result)
        self.assertEqual(len(self.events()), before + 2, "denied request reached credential-bearing upstream")

    def test_upstream_errors_redirect_and_timeout_fail_without_replay(self):
        self.deployment.start()
        mode_file = self.deployment.output / "upstream/mode"
        for mode in ("reject", "redirect", "timeout"):
            with self.subTest(mode=mode):
                mode_file.write_text(mode)
                before = len(self.events())
                with self.assertRaises((ValueError, subprocess.TimeoutExpired)):
                    self.deployment.run(timeout=3 if mode == "timeout" else 15)
                self.assertEqual(len(self.events()), before + 1, "request was retried, never arrived, or reached another endpoint")
                self.assertFalse((self.deployment.output / "report.md").exists())
        stopped = self.deployment.compose("stop", "agentgateway")
        self.assertEqual(stopped.returncode, 0, stopped.stderr)
        before = len(self.events())
        with self.assertRaises(ValueError):
            self.deployment.run(timeout=15)
        self.assertEqual(len(self.events()), before, "gateway loss triggered a bypass request")
        self.deployment.close()

    def test_invalid_upstream_ca_fails_before_http_request(self):
        config_path = self.deployment.staging / "gateway.json"
        config = json.loads(config_path.read_text())
        for route in config["routes"]:
            route["backends"][0]["policies"]["backendTLS"]["root"] = "/gateway/agentgateway.crt"
        config_path.write_text(json.dumps(config))
        self.deployment.start()
        result = self.probe('''
import json,os,ssl,urllib.request,urllib.error
request=urllib.request.Request('https://agentgateway:8443/github/repos/fixture/private',headers={'Authorization':'Bearer '+os.environ['ZENLOOP_PROXY_TOKEN']})
try:
    response=urllib.request.urlopen(request,context=ssl.create_default_context(cafile=os.environ['SSL_CERT_FILE']),timeout=8)
    status=response.status
except urllib.error.HTTPError as error:
    status=error.code
print(json.dumps(status))
''')
        self.assertGreaterEqual(result, 500)
        self.assertEqual(self.events(), [], "invalid upstream TLS still forwarded credential-bearing HTTP")

    def test_gateway_tls_and_workload_secret_boundary(self):
        self.deployment.start()
        result = self.probe('''
import json,os,socket,ssl
results={}
for name,ctx,hostname in [('untrusted',ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT),'agentgateway'),
                         ('wrong-host',ssl.create_default_context(cafile=os.environ['SSL_CERT_FILE']),'other.invalid')]:
    try:
        with socket.create_connection(('agentgateway',8443),timeout=5) as sock:
            with ctx.wrap_socket(sock,server_hostname=hostname): pass
        results[name]=False
    except ssl.SSLCertVerificationError: results[name]=True
results['no-provider-env']=not any(name in os.environ for name in ['ANTHROPIC_API_KEY','GITHUB_TOKEN'])
results['no-secret-mount']=not os.path.exists('/run/secrets/anthropic-key') and not os.path.exists('/run/secrets/github-token')
results['no-runtime-socket']=not os.path.exists('/var/run/docker.sock') and not os.path.exists('/run/docker.sock')
for port in (15000,15020,15021,9901):
    try:
        sock=socket.create_connection(('agentgateway',port),timeout=2); sock.close()
        results['admin-port-'+str(port)]=False
    except OSError: results['admin-port-'+str(port)]=True
try:
    sock=socket.create_connection(('upstream',8443),timeout=2); sock.close()
    results['upstream-isolated']=False
except OSError: results['upstream-isolated']=True
print(json.dumps(results))
''')
        self.assertTrue(all(result.values()), result)


if __name__ == "__main__":
    unittest.main()
