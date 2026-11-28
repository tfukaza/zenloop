"""OpenShell runner contracts; real runtime checks require an isolated gateway."""
import json
import os
from pathlib import Path
import subprocess
import sys
import shlex
from urllib.parse import urlsplit
import tempfile
import unittest
from unittest import mock


class RunnerTests(unittest.TestCase):
    def test_live_gate_precedes_secret_reads_and_output_creation(self):
        import openshell_demo as demo
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / 'run'
            env = os.environ.copy()
            env.pop('ZENLOOP_LIVE_TESTS', None)
            result = subprocess.run([sys.executable, demo.__file__, '--gateway', 'isolated', '--gateway-config', '/missing/gateway.toml',
                '--code-image', 'unused', '--example-image', 'unused', '--model', 'fixture-model',
                '--anthropic-key-file', '/missing/key', '--github-token-file', '/missing/token',
                '--github-repository', 'fixture/private', '--output', str(output)],
                env=env, capture_output=True, text=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('ZENLOOP_LIVE_TESTS', result.stderr)
            self.assertFalse(output.exists())

    def test_report_publication_failure_records_failed_validation(self):
        import openshell_demo as demo
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp)
            (output / 'result.json').write_text('{"text":"synthetic report"}')
            deployment = mock.MagicMock()
            deployment.output = output
            deployment.closed = True
            deployment.run.return_value = {'status':'passed'}
            original = Path.write_text
            def write(path, value, *args, **kwargs):
                if path.name == 'report.md':
                    raise OSError('synthetic report publication failure')
                return original(path, value, *args, **kwargs)
            with mock.patch.object(demo, 'Deployment', return_value=deployment), \
                 mock.patch.object(Path, 'write_text', write), self.assertRaises(OSError):
                demo.run_demo('unused','isolated','code','example','fixture-model','key','key','fixture/private',output)
            self.assertEqual(json.loads((output / 'validation.json').read_text())['status'], 'failed')
            self.assertFalse((output / 'report.md').exists())

    def test_existing_output_is_preserved(self):
        import openshell_demo as demo
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            marker = root / 'keep'
            marker.write_text('original')
            key = root / 'key'
            key.write_text('synthetic-secret')
            with mock.patch.object(demo.subprocess, 'run'), self.assertRaises((FileExistsError, ValueError)):
                demo.Deployment('unused', 'isolated', 'code', 'example', 'fixture-model', key, key,
                                'fixture/private', root)
            self.assertEqual(marker.read_text(), 'original')

    def test_failure_and_interruption_leave_failed_validation(self):
        import openshell_demo as demo
        for failure in (ValueError('synthetic'), subprocess.TimeoutExpired('workload', 1), KeyboardInterrupt()):
            with self.subTest(failure=type(failure).__name__), tempfile.TemporaryDirectory() as temp:
                deployment = mock.MagicMock()
                deployment.output = Path(temp)
                deployment.closed = False
                deployment.run.side_effect = failure
                def close():
                    deployment.closed = True
                deployment.close.side_effect = close
                with mock.patch.object(demo, 'Deployment', return_value=deployment), self.assertRaises(type(failure)):
                    demo.run_demo('unused', 'isolated', 'code', 'example', 'fixture-model', 'key', 'key',
                                  'fixture/private', Path(temp))
                validation = json.loads((Path(temp) / 'validation.json').read_text())
                self.assertEqual(validation['status'], 'failed')
                deployment.close.assert_called_once()
                self.assertFalse((Path(temp) / 'report.md').exists())


    def test_command_scopes_credentials_and_explicit_gateway(self):
        import openshell_demo as demo
        deployment = object.__new__(demo.Deployment)
        deployment.openshell = 'openshell'
        deployment.gateway = 'isolated'
        deployment.secrets = ['synthetic-anthropic', 'synthetic-github']
        with mock.patch.dict(os.environ, {'ANTHROPIC_API_KEY': 'ambient', 'GITHUB_TOKEN': 'ambient',
                                         'OPENSHELL_GATEWAY_INSECURE': 'true', 'OTHER_SECRET': 'synthetic-github'}), \
             mock.patch.object(demo.subprocess, 'run', return_value=subprocess.CompletedProcess([], 0)) as run:
            deployment.command('provider', 'create', '--credential', 'ANTHROPIC_API_KEY',
                               credential=('ANTHROPIC_API_KEY', 'synthetic-anthropic'))
            args, kwargs = run.call_args
            self.assertNotIn('synthetic-anthropic', args[0])
            self.assertNotIn('synthetic-github', args[0])
            self.assertEqual(args[0][1:3], ['--gateway', 'isolated'])
            self.assertEqual(kwargs['env']['ANTHROPIC_API_KEY'], 'synthetic-anthropic')
            self.assertNotIn('GITHUB_TOKEN', kwargs['env'])
            self.assertNotIn('OTHER_SECRET', kwargs['env'])
            self.assertNotIn('OPENSHELL_GATEWAY_INSECURE', kwargs['env'])
            deployment.command('sandbox', 'list')
            self.assertNotIn('ANTHROPIC_API_KEY', run.call_args.kwargs['env'])

    def test_profile_is_scoped_to_native_paths_and_workload_binaries(self):
        import openshell_demo as demo
        profile = demo.profile('fixture', 'github', 'https://api.github.com/repos/fixture/private', 'fixture/private')
        self.assertEqual(profile['endpoints'], [{'host': 'api.github.com', 'port': 443, 'protocol': 'rest',
            'enforcement': 'enforce', 'rules': [{'allow': {'method': 'GET', 'path': '/repos/fixture/private'}}]}])
        self.assertNotIn('/bin/sh', profile['binaries'])
        self.assertNotIn('curl', profile['binaries'])
        with self.assertRaises(ValueError):
            demo.profile('fixture', 'github', 'http://api.github.com/repos/fixture/private', 'fixture/private')

    def test_cleanup_continues_after_error_and_records_owned_resources(self):
        import openshell_demo as demo
        with tempfile.TemporaryDirectory() as temp:
            deployment = object.__new__(demo.Deployment)
            deployment.output = Path(temp)
            deployment.owned = [('profile', 'owned-profile'), ('provider', 'owned-provider'), ('sandbox', 'owned-sandbox')]
            deployment.gateway = 'isolated'
            deployment.closed = False
            deployment.staging = None
            deployment.command = mock.Mock(side_effect=[ValueError('delete failed'), None, None])
            with self.assertRaises(ValueError):
                deployment.close()
            self.assertEqual(deployment.command.call_args_list,
                [mock.call('sandbox', 'delete', 'owned-sandbox'), mock.call('provider', 'delete', 'owned-provider'),
                 mock.call('profile', 'delete', 'owned-profile')])
            self.assertFalse(deployment.closed)
            self.assertEqual(json.loads((Path(temp) / 'cleanup.json').read_text())['resources'], [['sandbox', 'owned-sandbox']])


    def test_preflight_rejects_untrusted_config_and_live_identity(self):
        import openshell_demo as demo
        config = """[openshell]
version=2
[openshell.gateway]
compute_driver="docker"
[openshell.gateway.tls]
cert_path="server.crt"
key_path="server.key"
client_ca_path="ca.crt"
[openshell.gateway.mtls_auth]
enabled=true
operator_enabled=true
[openshell.drivers.docker]
supervisor_network_mode="bridge"
[openshell.gateway.gateway_jwt]
signing_key_path="signing.pem"
public_key_path="public.pem"
kid_path="kid"
gateway_id="isolated"
"""
        status = {'server': 'https://127.0.0.1:17670', 'status': 'connected', 'version': '0.1.6',
                  'authentication': {'status': 'authenticated'}}
        variants = [(config, status), (config.replace('enabled=true', 'enabled=false', 1), status),
                    (config.replace('"docker"', '"podman"'), status),
                    (config, dict(status, version='0.1.5')),
                    (config, dict(status, server='http://127.0.0.1:17670')),
                    (config, dict(status, authentication={'status': 'unauthenticated'}))]
        for contents, live in variants:
            with self.subTest(config=contents, status=live), tempfile.TemporaryDirectory() as temp:
                deployment = object.__new__(demo.Deployment)
                deployment.gateway_config = Path(temp) / 'gateway.toml'
                deployment.gateway_config.write_text(contents)
                deployment.command = mock.Mock(side_effect=[subprocess.CompletedProcess([], 0, 'openshell 0.1.6'),
                    subprocess.CompletedProcess([], 0, json.dumps(live)),
                    subprocess.CompletedProcess([], 0, '{"compute_drivers":[{"name":"docker"}]}')])
                deployment.gateway = 'isolated'
                deployment.code_image = 'code'
                deployment.example_image = 'example'
                deployment.model = 'fixture-model'
                if contents == config and live == status:
                    deployment.preflight()
                    self.assertEqual(deployment.metadata['driver'], 'docker')
                else:
                    with self.assertRaises(ValueError):
                        deployment.preflight()


@unittest.skipUnless(os.environ.get('ZENLOOP_OPENSHELL_TESTS') == '1', 'set ZENLOOP_OPENSHELL_TESTS=1')
class RuntimeTests(unittest.TestCase):
    def test_real_native_reports_and_counting(self):
        import openshell_demo as demo
        required = ['ZENLOOP_OPENSHELL_GATEWAY', 'ZENLOOP_OPENSHELL_ANTHROPIC_URL',
                    'ZENLOOP_OPENSHELL_GITHUB_URL', 'ZENLOOP_OPENSHELL_ANTHROPIC_KEY_FILE',
                    'ZENLOOP_OPENSHELL_GITHUB_TOKEN_FILE', 'ZENLOOP_OPENSHELL_GATEWAY_CONFIG', 'ZENLOOP_OPENSHELL_EVIDENCE']
        missing = [name for name in required if not os.environ.get(name)]
        self.assertFalse(missing, 'opted-in suite requires synthetic fixture setup: ' + ', '.join(missing))
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / 'run'
            observations = Path(os.environ['ZENLOOP_OPENSHELL_EVIDENCE'])
            initial = len(observations.read_text().splitlines())
            try:
                evidence = demo.run_demo(os.environ.get('ZENLOOP_BINARY', 'openshell'),
                    os.environ['ZENLOOP_OPENSHELL_GATEWAY'],
                    os.environ.get('ZENLOOP_CODE_IMAGE', 'zenloop-code:demo'),
                    os.environ.get('ZENLOOP_EXAMPLE_IMAGE', 'zenloop-deployment-example:demo'),
                    'fixture-model', Path(os.environ['ZENLOOP_OPENSHELL_ANTHROPIC_KEY_FILE']),
                    Path(os.environ['ZENLOOP_OPENSHELL_GITHUB_TOKEN_FILE']), 'fixture/private', output,
                    fixture={'anthropic_url': os.environ['ZENLOOP_OPENSHELL_ANTHROPIC_URL'],
                             'github_url': os.environ['ZENLOOP_OPENSHELL_GITHUB_URL']},
                    gateway_config=Path(os.environ['ZENLOOP_OPENSHELL_GATEWAY_CONFIG']))
            except ValueError:
                diagnostics = list(output.glob('failed-*-stderr.log'))
                self.fail('\n'.join(path.read_text() for path in diagnostics))
            self.assertEqual(evidence['status'], 'passed')
            events = [json.loads(line) for line in observations.read_text().splitlines()[initial:]]
            self.assertEqual(len(events), 6, events)
            self.assertTrue(all(event['status'] == 200 for event in events), events)
            self.assertEqual(sum(event['path'] == '/v1/messages' for event in events), 4)
            self.assertEqual(sum(event['path'] == '/v1/messages/count_tokens' for event in events), 1)
            self.assertEqual(sum(event['path'] == '/repos/fixture/private' for event in events), 1)
            for keyfile in ('ZENLOOP_OPENSHELL_ANTHROPIC_KEY_FILE', 'ZENLOOP_OPENSHELL_GITHUB_TOKEN_FILE'):
                sentinel = Path(os.environ[keyfile]).read_text().strip().encode()
                self.assertTrue(sentinel)
                for path in output.rglob('*'):
                    if path.is_file():
                        self.assertNotIn(sentinel, path.read_bytes(), str(path))
            for report in ('report.md', 'combined/report.md'):
                self.assertTrue((output / report).is_file())


    def test_filesystem_binary_destination_socket_and_detachment_boundaries(self):
        import openshell_demo as demo
        required = ['ZENLOOP_OPENSHELL_GATEWAY', 'ZENLOOP_OPENSHELL_GATEWAY_CONFIG',
                    'ZENLOOP_OPENSHELL_ANTHROPIC_URL', 'ZENLOOP_OPENSHELL_GITHUB_URL',
                    'ZENLOOP_OPENSHELL_ANTHROPIC_KEY_FILE', 'ZENLOOP_OPENSHELL_GITHUB_TOKEN_FILE',
                    'ZENLOOP_OPENSHELL_EVIDENCE']
        missing = [name for name in required if not os.environ.get(name)]
        self.assertFalse(missing, 'opted-in security suite needs synthetic fixture: ' + ', '.join(missing))
        events = Path(os.environ['ZENLOOP_OPENSHELL_EVIDENCE'])
        self.assertTrue(events.is_file(), 'trusted upstream evidence must exist')
        def observed():
            return events.read_text().splitlines()
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp) / 'run'
            deployment = demo.Deployment(os.environ.get('ZENLOOP_BINARY', 'openshell'),
                os.environ['ZENLOOP_OPENSHELL_GATEWAY'], os.environ.get('ZENLOOP_CODE_IMAGE', 'zenloop-code:demo'),
                os.environ.get('ZENLOOP_EXAMPLE_IMAGE', 'zenloop-deployment-example:demo'), 'fixture-model',
                Path(os.environ['ZENLOOP_OPENSHELL_ANTHROPIC_KEY_FILE']),
                Path(os.environ['ZENLOOP_OPENSHELL_GITHUB_TOKEN_FILE']), 'fixture/private', root,
                fixture={'anthropic_url': os.environ['ZENLOOP_OPENSHELL_ANTHROPIC_URL'],
                         'github_url': os.environ['ZENLOOP_OPENSHELL_GITHUB_URL']},
                gateway_config=Path(os.environ['ZENLOOP_OPENSHELL_GATEWAY_CONFIG']))
            self.addCleanup(deployment.close)
            deployment.start()
            sandbox = deployment.prefix + '-example'
            count = ['/usr/local/bin/workload', '-mode', 'count', '-cwd', '/workspace']
            environment = deployment.execute(sandbox, ['/usr/bin/env']).stdout
            self.assertIn('ANTHROPIC_API_KEY=', environment)
            self.assertIn('ZENLOOP_GITHUB_TOKEN=', environment)
            for keyfile in ('ZENLOOP_OPENSHELL_ANTHROPIC_KEY_FILE', 'ZENLOOP_OPENSHELL_GITHUB_TOKEN_FILE'):
                self.assertFalse(Path(os.environ[keyfile]).read_text().strip() in environment, 'raw upstream credential present in workload environment')
            before = len(observed())
            try:
                allowed = deployment.execute(sandbox, count)
            except ValueError:
                details = deployment.command('logs', sandbox, '--source', 'sandbox', '-n', '30').stdout
                self.fail((root / 'failed-exec-stderr.log').read_text() + '\n' + details)
            self.assertEqual(json.loads(allowed.stdout)['tokens'], 137)
            self.assertEqual(len(observed()), before + 1, 'positive control must reach fixture')
            deployment.execute(sandbox, ['/bin/sh', '-c', 'printf writable > /workspace/probe; test -s /workspace/probe'])
            with self.assertRaises(ValueError):
                deployment.execute(sandbox, ['/bin/sh', '-c', 'printf forbidden > /usr/local/bin/zlc'])
            deployment.execute(sandbox, ['/bin/sh', '-c', 'test ! -e /var/run/docker.sock && test ! -e /run/podman/podman.sock'])
            deployment.execute(sandbox, ['/bin/cp', '/usr/local/bin/workload', '/workspace/unapproved-client'])
            before = len(observed())
            with self.assertRaises(ValueError):
                deployment.execute(sandbox, ['/workspace/unapproved-client', '-mode', 'count', '-cwd', '/workspace'])
            self.assertEqual(len(observed()), before, 'unapproved executable reached fixture')
            config = root / 'workspace/.zenloop/config.yaml'
            original = config.read_text()
            changed = json.loads(original)
            changed['model']['base_url'] = os.environ['ZENLOOP_OPENSHELL_ANTHROPIC_URL'] + '/forbidden'
            config.write_text(json.dumps(changed))
            deployment.command('sandbox', 'upload', '--no-git-ignore', sandbox,
                               str(config), '/workspace/.zenloop/config.yaml')
            with self.assertRaises(ValueError):
                deployment.execute(sandbox, count)
            self.assertEqual(len(observed()), before, 'unapproved path reached fixture')
            config.write_text(original)
            deployment.command('sandbox', 'upload', '--no-git-ignore', sandbox,
                               str(config), '/workspace/.zenloop/config.yaml')
            # Probe the trusted fixture rather than a real cloud metadata service.
            fixture_url = urlsplit(os.environ['ZENLOOP_OPENSHELL_ANTHROPIC_URL'])
            socket_path = shlex.quote('/dev/tcp/' + fixture_url.hostname + '/' + str(fixture_url.port or 443))
            with self.assertRaises(ValueError):
                deployment.execute(sandbox, ['/bin/bash', '-c',
                    'unset HTTP_PROXY HTTPS_PROXY ALL_PROXY; echo forbidden > ' + socket_path], timeout=5)
            self.assertEqual(len(observed()), before)
            deployment.command('sandbox', 'provider', 'detach', sandbox,
                               deployment.prefix + '-anthropic', '--wait')
            with self.assertRaises(ValueError):
                deployment.execute(sandbox, count)
            self.assertEqual(len(observed()), before, 'detached provider still reached fixture')


if __name__ == '__main__':
    unittest.main()
