#!/usr/bin/env python3
"""Build and verify two Compose services, requiring no model credentials."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import uuid

ROOT = Path(__file__).resolve().parents[3]


def run(args, *, env=None, timeout=60, check=True):
    try:
        result = subprocess.run(args, cwd=ROOT, env=env, text=True, capture_output=True, timeout=timeout)
    except subprocess.TimeoutExpired as error:
        hint = ' Start or repair Docker Engine/Desktop first.' if args[:2] == ['docker', 'info'] else ''
        raise RuntimeError(f"{' '.join(args)} timed out after {timeout}s; process stopped.{hint}") from error
    if check and result.returncode:
        raise RuntimeError(f"{args[0]} failed ({result.returncode}):\n{result.stdout[-6000:]}\n{result.stderr[-6000:]}")
    return result


def verify_services(services):
    """Check actual deployed container grants, separately from model assertions."""
    if len(services) != 2:
        raise AssertionError("expected exactly two runtime containers")
    by_name = {item['Config']['Labels']['com.docker.compose.service']: item for item in services}
    app, worker = by_name['zenloop'], by_name['tool-worker']
    for service in (app, worker):
        policy = service['HostConfig']
        assert policy['ReadonlyRootfs'] and not policy['Privileged']
        assert service['Config']['User'] == '65532:65532'
        assert policy['Memory'] > 0 and policy['PidsLimit'] > 0 and policy['NanoCpus'] > 0
        assert 'ALL' in policy['CapDrop']
        assert any(option.startswith('no-new-privileges') for option in policy['SecurityOpt'])
        assert not policy['PortBindings']
        mounts = {item['Destination'] for item in service['Mounts']}
        assert '/var/run/docker.sock' not in mounts and '/run/secrets/ca-key.pem' not in mounts
    assert len(app['NetworkSettings']['Networks']) == 2
    assert len(worker['NetworkSettings']['Networks']) == 1
    worker_mounts = {item['Destination'] for item in worker['Mounts']}
    required = {'/workspace', '/run/secrets/ca.pem', '/run/secrets/worker-cert.pem', '/run/secrets/worker-key.pem'}
    assert required <= worker_mounts <= required | {'/tmp'}
    assert '/run/secrets/app-key.pem' in {item['Destination'] for item in app['Mounts']}
    assert not any(value.startswith(('ZENLOOP_APP_SECRET=', 'OPENAI_API_KEY=', 'ANTHROPIC_API_KEY=')) for value in worker['Config']['Env'])
    return app, worker


def main():
    run(['docker', 'info', '--format', '{{.OSType}}'], timeout=15)
    run(['docker', 'compose', 'version'], timeout=15)
    project = 'zenloop-worker-' + uuid.uuid4().hex[:12]
    token = uuid.uuid4().hex
    env = dict(os.environ, TOOL_WORKER_DEMO_TOKEN=token)
    compose = ['docker', 'compose', '-p', project, '-f', 'sdk/examples/toolworker/compose.yaml']
    with tempfile.TemporaryDirectory(prefix='zenloop-worker-') as temp:
        certs = Path(temp) / 'certs'
        env['TOOL_WORKER_CERT_DIR'] = str(certs)
        run(['go', 'run', './sdk/examples/toolworker/cmd/devcert', '-out', str(certs)], timeout=120)
        try:
            run(compose + ['up', '--build', '--abort-on-container-exit', '--exit-code-from', 'zenloop'], env=env, timeout=600)
            ids = run(compose + ['ps', '-aq'], env=env).stdout.split()
            services = json.loads(run(['docker', 'inspect', *ids]).stdout)
            app, worker = verify_services(services)
            assert app['State']['ExitCode'] == 0
            worker_network = next(iter(worker['NetworkSettings']['Networks']))
            network = json.loads(run(['docker', 'network', 'inspect', worker_network]).stdout)[0]
            assert network['Internal']
            output = run(['docker', 'logs', app['Id']]).stdout
            report = json.loads(output)
            assert report['status'] == 'ok' and report['token'] == token
            destination = Path(temp) / 'report.txt'
            run(['docker', 'cp', worker['Id'] + ':/workspace/report.txt', str(destination)])
            assert destination.read_text() == token + '\nshell-ok\n'
            print(json.dumps({'status': 'ok', 'services': 2, 'report': report}))
        except BaseException:
            diagnostic = run(compose + ['logs', '--no-color', '--tail', '60'], env=env, timeout=20, check=False)
            print(diagnostic.stdout[-10000:])
            raise
        finally:
            run(compose + ['down', '--volumes', '--remove-orphans'], env=env, timeout=60)


if __name__ == '__main__':
    try:
        main()
    except (RuntimeError, AssertionError) as error:
        sys.exit(str(error) or 'Tool worker acceptance check failed')
