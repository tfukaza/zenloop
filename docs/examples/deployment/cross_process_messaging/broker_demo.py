#!/usr/bin/env python3
"""Orchestrate two Code agents and Broker; optional Agentgateway inference."""
import argparse
import json
import os
import re
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import uuid

from ..agentgateway import agentgateway_demo as gateway
from ..local_keychain import repository_demo as demo


def certificates(stage):
    gateway.certificates(stage)
    for name in ('broker', 'lead', 'worker'):
        gateway.openssl('req', '-new', '-newkey', 'rsa:2048', '-nodes', '-keyout', str(stage / (name + '.key')),
                        '-out', str(stage / (name + '.csr')), '-subj', '/CN=' + name)
        extension = stage / 'broker-extension.cnf'
        extension.write_text('subjectAltName=' + ('DNS:broker\nextendedKeyUsage=serverAuth\n' if name == 'broker' else
                             'URI:spiffe://zenloop.demo/workload/' + name + '\nextendedKeyUsage=clientAuth\n'))
        gateway.openssl('x509', '-req', '-in', str(stage / (name + '.csr')), '-CA', str(stage / 'ca.pem'),
                        '-CAkey', str(stage / 'ca.key'), '-CAcreateserial', '-out', str(stage / (name + '.crt')),
                        '-days', '1', '-extfile', str(extension))


class Deployment:
    compose = gateway.Deployment.compose
    close = gateway.Deployment.close

    def __init__(self, output, team_image, broker_image, model, key_file=None, *, fixture=False):
        if os.getuid() == 0: raise ValueError('a nonroot host user is required')
        if not fixture and (not model.strip() or key_file is None):
            raise ValueError('live runs require an explicit model and credential file')
        self.output = Path(output).resolve()
        self.output.mkdir(parents=True, mode=0o700, exist_ok=False)
        self.staging = Path(tempfile.mkdtemp(prefix='zenloop-broker-'))
        self.project = 'zenloop-broker-' + uuid.uuid4().hex[:12]
        self.closed = False
        self.fixture = fixture
        self.secrets = []
        try:
            certificates(self.staging)
            (self.staging / 'data').mkdir(mode=0o700)
            user = f'{os.getuid()}:{os.getgid()}'
            common = {'user': user, 'cap_drop': ['ALL'], 'security_opt': ['no-new-privileges:true']}
            services = {'broker': {**common, 'image': broker_image, 'networks': ['messaging'],
                'command': ['-listen', ':8443', '-data', '/data/state', '-valkey', '/usr/local/bin/valkey-server',
                            '-namespace', 'deployment-demo', '-tls-cert', '/run/broker/broker.crt', '-tls-key', '/run/broker/broker.key',
                            '-tls-client-ca', '/run/broker/ca.pem', '-tls-client-identities',
                            'spiffe://zenloop.demo/workload/lead,spiffe://zenloop.demo/workload/worker'],
                'volumes': [f'{self.staging / "data"}:/data'] + [f'{self.staging / n}:/run/broker/{n}:ro' for n in ('broker.crt', 'broker.key', 'ca.pem')]}}
            self.token = 'fixture-not-a-provider-key'
            if not fixture:
                self.token = gateway.issue_token(self.staging)
                key = Path(key_file).read_text().strip()
                if not key or any(ord(c) < 33 or ord(c) > 126 for c in key):
                    raise ValueError('invalid credential file')
                self.secrets = [key, self.token]
                (self.staging / 'anthropic-key').write_text(key)
                config = gateway.gateway_config('unused/unused')
                config['routes'] = config['routes'][:2]
                demo.write_json(self.staging / 'gateway.json', config)
                services['agentgateway'] = {**common, 'image': gateway.GATEWAY_IMAGE, 'networks': ['model', 'egress'],
                    'command': ['-f', '/gateway/gateway.json'],
                    'volumes': [f'{self.staging / n}:/gateway/{n}:ro' for n in ('gateway.json', 'jwks.json', 'agentgateway.crt', 'agentgateway.key', 'ca.pem', 'anthropic-key')]}
                services['probe'] = {**common, 'image': gateway.PROBE_IMAGE, 'networks': ['model'],
                    'entrypoint': ['python3'], 'stdin_open': True,
                    'volumes': [f'{self.staging / "ca.pem"}:/run/ca.pem:ro']}
            for role in ('lead', 'worker'):
                directory = self.output / role
                demo.prepare(directory, model or 'fixture-model', source='env')
                (directory / 'artifacts').mkdir(mode=0o700)
                config_file = directory / 'workspace/.zenloop/config.yaml'
                config = json.loads(config_file.read_text())
                config['defaults']['limits']['max_model_calls'] = 8
                if not fixture:
                    config['session']['clients'] = {'anthropic': {'provider': 'anthropic', 'connection': {'gateway': {'credential': {'source': 'env', 'variable': 'ZENLOOP_PROXY_TOKEN'}, 'url': 'https://agentgateway:8443/anthropic'}}}}
                demo.write_json(config_file, config)
                services[role] = {**common, 'image': team_image, 'networks': ['messaging'] + ([] if fixture else ['model']),
                    'command': ['-role', role] + (['-fixture'] if fixture else []),
                    'environment': {'SSL_CERT_FILE': '/run/broker/ca.pem', 'ZENLOOP_PROXY_TOKEN': self.token, 'ZENLOOP_DEMO_TEST_KEY': 'fixture-not-a-provider-key'},
                    'volumes': [f'{directory / "workspace"}:/workspace', f'{directory / "artifacts"}:/artifacts',
                                f'{self.staging / "ca.pem"}:/run/broker/ca.pem:ro',
                                f'{self.staging / (role + ".crt")}:/run/broker/client.crt:ro',
                                f'{self.staging / (role + ".key")}:/run/broker/client.key:ro']}
            demo.write_json(self.staging / 'compose.json', {'services': services, 'networks': {'messaging': {'internal': True}, 'model': {'internal': True}, 'egress': {}}})
            for path in self.staging.iterdir():
                if path.is_file(): path.chmod(0o600)
            identities = {}
            for image in (team_image, broker_image) + (() if fixture else (gateway.GATEWAY_IMAGE, gateway.PROBE_IMAGE)):
                identities[image] = subprocess.run(['docker', 'image', 'inspect', '--format', '{{.Id}} {{.Os}}/{{.Architecture}}', image], check=True, capture_output=True, text=True, timeout=15).stdout.strip()
            demo.write_json(self.output / 'run.json', {'project': self.project, 'compose_file': str(self.staging / 'compose.json'), 'private_staging': str(self.staging), 'fixture': fixture, 'model': model, 'image_identities': identities, 'platform': '/'.join((os.uname().sysname, os.uname().machine))})
        except BaseException:
            shutil.rmtree(self.staging)
            raise

    def start(self):
        result = self.compose('up', '-d', '--pull', 'never', 'broker')
        if result.returncode: raise ValueError('service startup failed')
        # Startup logs precede the worker's real authenticated Open.
        deadline = time.monotonic() + 30
        while True:
            result = self.compose('logs', 'broker')
            if 'zlc-broker ready:' in result.stdout: break
            if time.monotonic() >= deadline: raise ValueError('Broker readiness timed out')
            time.sleep(.1)
        if not self.fixture:
            # Reuse gateway configuration validation and verified HTTPS readiness.
            gateway.Deployment.start(self)

    def run(self, timeout=180):
        started = time.monotonic()
        for role in ('worker', 'lead'):
            result = self.compose('up', '-d', '--pull', 'never', role)
            if result.returncode: raise ValueError(role + ' startup failed')
            if role == 'worker': self.wait_artifact('worker', 'ready.json', started, timeout)
        for role in ('lead', 'worker'):
            self.wait_artifact(role, 'result.json', started, timeout)
        try:
            self.wait_exit(started, timeout)
        finally:
            for role in ('lead', 'worker'):
                result = self.compose('logs', role)
                self.save_logs(role, result)
        stats = self.compose('ps', '-q')
        if stats.returncode == 0 and stats.stdout.split():
            sample = subprocess.run(['docker', 'stats', '--no-stream', '--format', '{{json .}}', *stats.stdout.split()], capture_output=True, text=True, timeout=15)
            if sample.returncode == 0: (self.output / 'resources.jsonl').write_text(sample.stdout)
        return validate(self.output)

    def wait_exit(self, started, timeout):
        inventory = self.compose('ps', '--all', '-q', 'lead', 'worker')
        containers = inventory.stdout.split()
        if inventory.returncode or len(containers) != 2 or not all(re.fullmatch('[a-f0-9]{12,64}', c) for c in containers):
            raise ValueError('cannot identify owned workloads')
        result = subprocess.run(['docker', 'wait', *containers], check=True, capture_output=True, text=True,
                                timeout=max(.01, timeout - (time.monotonic() - started)))
        if result.stdout.split() != ['0', '0']: raise ValueError('workload shutdown failed')

    def save_logs(self, role, result):
        text = result.stdout + result.stderr
        for secret in self.secrets: text = text.replace(secret, '[redacted]')
        (self.output / role / 'stderr.log').write_text(text)

    def wait_artifact(self, role, name, started, timeout):
        path = self.output / role / 'artifacts' / name
        while not path.exists():
            if time.monotonic() - started > timeout: raise TimeoutError(role + ' timed out')
            state = self.compose('ps', '--all', '--format', 'json', role)
            if '"State":"exited"' in state.stdout.replace(' ', ''):
                logs = self.compose('logs', role)
                self.save_logs(role, logs)
                raise ValueError(role + ' exited before ' + name)
            time.sleep(.1)


def validate(output):
    """Inspect independently fixed facts, actual tool results, and delivery input."""
    output = Path(output)
    roles = {}
    for role in ('lead', 'worker'):
        directory = output / role
        if demo.snapshot(directory / 'workspace') != demo.fixture_snapshot(): raise ValueError('workspace modified')
        result = json.loads((directory / 'artifacts/result.json').read_text())
        if result.get('stop_reason') != 'complete' or result.get('error'): raise ValueError('task did not complete')
        ready = json.loads((directory / 'artifacts/ready.json').read_text())
        transcript = list((directory / 'artifacts/transcripts').glob('*/*.jsonl'))
        if len(transcript) != 1: raise ValueError('missing transcript')
        messages = [json.loads(line).get('message', {}).get('Message', {}) for line in transcript[0].read_text().splitlines()]
        calls = [c for m in messages for c in m.get('tool_calls', []) if c.get('name') == 'publish']
        results = [r for m in messages for r in m.get('tool_results', []) if r.get('name') == 'publish' and not r.get('error')]
        if len(calls) != 1 or len(results) != 1 or results[0].get('data', {}).get('recipients') != 1: raise ValueError('missing successful publication')
        for filename in (('README.md',) if role == 'lead' else ('stock.go', 'stock_test.go')):
            expected = ''.join(str(i) + ': ' + line + '\n' for i, line in enumerate((demo.FIXTURE / filename).read_text().splitlines(), 1))
            reads = [r for m in messages for r in m.get('tool_results', []) if r.get('name') == 'read' and not r.get('error') and r.get('data', {}).get('path') in (filename, '/workspace/' + filename)]
            if len(reads) != 1 or reads[0]['data'].get('text') != expected or reads[0]['data'].get('truncated'):
                raise ValueError('missing complete repository read: ' + filename)
        roles[role] = (ready, result, messages, calls[0])
    lead, worker = roles['lead'], roles['worker']
    if lead[0]['agent'] == worker[0]['agent'] or lead[0]['queue'] != worker[0]['queue']: raise ValueError('invalid team identities')
    for receiver, sender in ((lead, worker), (worker, lead)):
        body = sender[3]['arguments']['body']
        if not any(m.get('role') == 'user' and body in m.get('text', '') and sender[0]['agent'] in m.get('text', '') for m in receiver[2]): raise ValueError('findings bypassed Broker delivery')
    report = lead[1].get('text', '')
    if not all(t in report for t in ('FINAL REPORT', 'README.md', 'stock.go', 'stock_test.go', 'Available(7, 2) = 5', 'Available(2, 5) = 0')): raise ValueError('incomplete combined report')
    return {'status': 'passed', 'lead': lead[0]['agent'], 'worker': worker[0]['agent'], 'queue': lead[0]['queue']}


def run_demo(output, team_image, broker_image, model='', key_file=None, *, fixture=False, timeout=180):
    if timeout <= 0: raise ValueError('timeout must be positive')
    started = time.monotonic()
    deployment = Deployment(output, team_image, broker_image, model, key_file, fixture=fixture)
    result = {'status': 'failed'}
    try:
        deployment.start()
        result = deployment.run(timeout)
        deployment.close()
        (deployment.output / 'report.md').write_text(json.loads((deployment.output / 'lead/artifacts/result.json').read_text())['text'] + '\n')
    except BaseException:
        result = {'status': 'failed'}
        raise
    finally:
        try:
            deployment.close()
        finally:
            if not deployment.closed: result['status'] = 'failed'
            result['cleanup'] = 'passed' if deployment.closed else 'failed'
            result['elapsed_seconds'] = round(time.monotonic() - started, 3)
            demo.write_json(deployment.output / 'validation.json', result)

    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--team-image', default='zenloop-team:demo')
    parser.add_argument('--broker-image', default='zlc-broker:demo')
    parser.add_argument('--fixture', action='store_true')
    parser.add_argument('--model', default='')
    parser.add_argument('--anthropic-key-file', type=Path)
    parser.add_argument('--timeout', type=float, default=180)
    args = parser.parse_args()
    if not args.fixture and os.environ.get('ZENLOOP_LIVE_TESTS') != '1': parser.error('live runs require ZENLOOP_LIVE_TESTS=1')
    print(json.dumps(run_demo(args.output, args.team_image, args.broker_image, args.model, args.anthropic_key_file, fixture=args.fixture, timeout=args.timeout)))


if __name__ == '__main__':
    main()
