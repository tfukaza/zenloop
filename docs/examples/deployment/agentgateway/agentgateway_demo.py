#!/usr/bin/env python3
"""Run Code and a typed GitHub example behind a private Agentgateway."""
import argparse
import base64
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time
import uuid

from ..local_keychain import repository_demo as demo

GATEWAY_IMAGE = 'cr.agentgateway.dev/agentgateway:v1.7.0@sha256:60216aafb03d37f94e952ff3d51d2f630a65b10ecaebdc0a864882f92610c45b'
PROBE_IMAGE = 'python:3.12-slim'
BUNDLE = Path(__file__).resolve().parent


def openssl(*args, input=None):
    return subprocess.run(['openssl', *args], input=input, capture_output=True, check=True, timeout=20).stdout


def b64(value):
    return base64.urlsafe_b64encode(value).rstrip(b'=')


def issue_token(staging, **claims):
    payload = {'iss': 'zenloop-demo', 'aud': 'zenloop-tier3', 'sub': 'repository-reviewer',
               'exp': int(time.time()) + 900, **claims}
    signing = b'.'.join((b64(json.dumps({'alg': 'RS256', 'kid': 'demo'}).encode()), b64(json.dumps(payload).encode())))
    signature = openssl('dgst', '-sha256', '-sign', str(staging / 'signing.key'), input=signing)
    return (signing + b'.' + b64(signature)).decode()


def certificates(staging):
    openssl('req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', str(staging / 'ca.key'),
            '-out', str(staging / 'ca.pem'), '-days', '1', '-subj', '/CN=ZenLoop demo CA')
    for host in ('agentgateway', 'upstream'):
        openssl('req', '-new', '-newkey', 'rsa:2048', '-nodes', '-keyout', str(staging / (host + '.key')),
                '-out', str(staging / (host + '.csr')), '-subj', '/CN=' + host)
        ext = staging / 'extension.cnf'
        ext.write_text('subjectAltName=DNS:' + host + '\nextendedKeyUsage=serverAuth\n')
        openssl('x509', '-req', '-in', str(staging / (host + '.csr')), '-CA', str(staging / 'ca.pem'),
                '-CAkey', str(staging / 'ca.key'), '-CAcreateserial', '-out', str(staging / (host + '.crt')),
                '-days', '1', '-extfile', str(ext))
    openssl('genrsa', '-out', str(staging / 'signing.key'), '2048')
    modulus = openssl('rsa', '-in', str(staging / 'signing.key'), '-noout', '-modulus').decode().strip().split('=')[1]
    demo.write_json(staging / 'jwks.json', {'keys': [{'kty': 'RSA', 'alg': 'RS256', 'kid': 'demo', 'e': 'AQAB',
                      'n': b64(bytes.fromhex(modulus)).decode()}]})


def gateway_config(repository, fixture=False):
    routes = []
    for name, method, incoming, outgoing, host, credential, header in (
        ('messages', 'POST', '/anthropic/v1/messages', '/v1/messages', 'api.anthropic.com', 'anthropic-key', 'x-api-key'),
        ('count', 'POST', '/anthropic/v1/messages/count_tokens', '/v1/messages/count_tokens', 'api.anthropic.com', 'anthropic-key', 'x-api-key'),
        ('github', 'GET', '/github/repos/' + repository, '/repos/' + repository, 'api.github.com', 'github-token', 'authorization')):
        backend_host = 'upstream' if fixture else host
        routes.append({'name': name, 'hostnames': ['agentgateway'],
            'matches': [{'path': {'exact': incoming}, 'method': method}],
            'policies': {'authorization': {'rules': [{'allow': 'jwt.sub == "repository-reviewer" && request.uri == "https://agentgateway:8443' + incoming + '"'}]},
                'urlRewrite': {'authority': {'full': backend_host}, 'path': {'full': outgoing}},
                'requestHeaderModifier': {'remove': ['authorization', 'x-api-key', 'x-goog-api-key', 'proxy-authorization', 'forwarded', 'x-forwarded-host', 'x-forwarded-proto', 'x-envoy-original-dst-host'],
                    'set': {'user-agent': 'zenloop-deployment-demo', 'accept': 'application/json'}}},
            'backends': [{'host': backend_host + (':8443' if fixture else ':443'), 'policies': {
                'backendTLS': {'hostname': backend_host, **({'root': '/gateway/ca.pem'} if fixture else {})},
                'backendAuth': {'key': {'value': {'file': '/gateway/' + credential}, 'location': {'header': {'name': header, 'prefix': 'Bearer ' if header == 'authorization' else ''}}}}}}]})
    return {'config': {'adminAddr': 'off', 'statsAddr': '127.0.0.1:15020', 'readinessAddr': '127.0.0.1:15021', 'modelCatalog': []},
        'gateways': {'default': {'port': 8443, 'protocol': 'HTTPS', 'tls': {'cert': '/gateway/agentgateway.crt', 'key': '/gateway/agentgateway.key'},
            'jwtAuth': {'mode': 'strict', 'issuer': 'zenloop-demo', 'audiences': ['zenloop-tier3'], 'jwks': {'file': '/gateway/jwks.json'},
                        'jwtValidationOptions': {'requiredClaims': ['exp', 'iss', 'aud', 'sub']}}}}, 'routes': routes}


def verify_github(directory, repository):
    found = []
    for transcript in (directory / 'transcripts').glob('*/*.jsonl'):
        for line in transcript.read_text().splitlines():
            record = json.loads(line)
            message = record.get('message', {}).get('Message', {})
            for result in message.get('tool_results', []):
                data = result.get('data', {})
                if result.get('name') == 'github_repository' and not result.get('error') and isinstance(data, dict) and data.get('full_name') == repository:
                    found.append(data)
    # Transcript shape is shared with repository_demo's authoritative validator.
    if len(found) != 1 or found[0].get('private') is not True or not found[0].get('default_branch'):
        raise ValueError('missing successful GitHub metadata tool evidence')
    report = json.loads((directory / 'result.json').read_text())['text']
    if repository not in report or found[0]['default_branch'] not in report or 'private' not in report.lower():
        raise ValueError('report is missing GitHub metadata')


class Deployment:
    def __init__(self, output, code_image, example_image, model, anthropic_key_file, github_token_file, github_repository, *, fixture=False):
        if not re.fullmatch(r'[A-Za-z0-9_-][A-Za-z0-9_.-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*', github_repository):
            raise ValueError('github repository must be OWNER/REPO')
        if os.getuid() == 0 or not model.strip():
            raise ValueError('a nonroot host user and explicit model are required')
        secrets = []
        for path in (anthropic_key_file, github_token_file):
            value = Path(path).read_text().strip()
            if not value or any(ord(c) < 33 or ord(c) > 126 for c in value):
                raise ValueError('credential file must contain a nonempty printable token')
            secrets.append(value)
        image_ids = {}
        for image in (code_image, example_image, GATEWAY_IMAGE, PROBE_IMAGE):
            image_ids[image] = subprocess.run(['docker', 'image', 'inspect', '--format', '{{.Id}} {{.Os}}/{{.Architecture}}', image], capture_output=True, text=True, check=True, timeout=15).stdout.strip()
        self.repository = github_repository
        self.output = Path(output).resolve()
        demo.prepare(self.output, model)
        self.staging = Path(tempfile.mkdtemp(prefix='zenloop-gateway-'))
        self.project = 'zenloop-gateway-' + uuid.uuid4().hex[:12]
        self.fixture = fixture
        self.public_ca = self.staging / 'ca.pem'
        self.closed = False
        try:
            certificates(self.staging)
            self.token = issue_token(self.staging)
            for name, value in zip(('anthropic-key', 'github-token'), secrets):
                (self.staging / name).write_text(value)
            demo.write_json(self.staging / 'gateway.json', gateway_config(github_repository, fixture))
            config_path = self.output / 'workspace/.zenloop/config.yaml'
            config = json.loads(config_path.read_text())
            config['session']['clients'] = {'anthropic': {'provider': 'anthropic', 'connection': {'gateway': {'credential': {'source': 'env', 'variable': 'ZENLOOP_PROXY_TOKEN'}, 'url': 'https://agentgateway:8443/anthropic'}}}}
            demo.write_json(config_path, config)
            for name in ('transcripts', 'combined', 'upstream'):
                (self.output / name).mkdir(mode=0o700)
            (self.output / 'combined/transcripts').mkdir(mode=0o700)
            common = {'user': f'{os.getuid()}:{os.getgid()}', 'cap_drop': ['ALL'], 'security_opt': ['no-new-privileges:true'], 'networks': ['workload'],
                'environment': {'SSL_CERT_FILE': '/run/ca.pem', 'ZENLOOP_PROXY_TOKEN': self.token},
                'volumes': [f'{self.public_ca}:/run/ca.pem:ro', f'{self.output / "workspace"}:/workspace', f'{self.output / "transcripts"}:/artifacts']}
            services = {'agentgateway': {'image': GATEWAY_IMAGE, 'user': common['user'], 'cap_drop': ['ALL'], 'security_opt': ['no-new-privileges:true'],
                'command': ['-f', '/gateway/gateway.json'], 'networks': ['workload', 'egress'],
                'volumes': [f'{self.staging / name}:/gateway/{name}:ro' for name in ('gateway.json', 'jwks.json', 'agentgateway.crt', 'agentgateway.key', 'ca.pem', 'anthropic-key', 'github-token')]},
                'code': {**common, 'image': code_image, 'stdin_open': True},
                'example': {**common, 'image': example_image, 'stdin_open': True,
                    'environment': {**common['environment'], 'ZENLOOP_GITHUB_URL': 'https://agentgateway:8443/github/repos/' + github_repository, 'ZENLOOP_GITHUB_REPOSITORY': github_repository, 'ZENLOOP_GITHUB_TOKEN': self.token},
                    'volumes': [f'{self.public_ca}:/run/ca.pem:ro', f'{self.output / "workspace"}:/workspace', f'{self.output / "combined/transcripts"}:/artifacts']},
                'probe': {**common, 'image': PROBE_IMAGE, 'entrypoint': ['python3'], 'stdin_open': True}}
            if fixture:
                services['agentgateway']['networks'].append('upstream')
                services['upstream'] = {'image': PROBE_IMAGE, 'user': common['user'], 'networks': ['upstream'], 'cap_drop': ['ALL'],
                    'command': ['python3', '/fixture/upstream.py', '--cert', '/fixture/upstream.crt', '--key', '/fixture/upstream.key', '--evidence', '/evidence/requests.jsonl', '--repository', github_repository,
                                '--anthropic-key-file', '/run/secrets/anthropic-key', '--github-token-file', '/run/secrets/github-token'],
                    'volumes': [f'{BUNDLE / "upstream.py"}:/fixture/upstream.py:ro', f'{demo.FIXTURE}:/repository:ro', f'{self.output / "upstream"}:/evidence'] +
                        [f'{self.staging / name}:/fixture/{name}:ro' for name in ('upstream.crt', 'upstream.key')] +
                        [f'{self.staging / name}:/run/secrets/{name}:ro' for name in ('anthropic-key', 'github-token')]}
            demo.write_json(self.staging / 'compose.json', {'services': services, 'networks': {'workload': {'internal': True}, 'egress': {}, 'upstream': {'internal': True}}})
            for path in self.staging.iterdir():
                path.chmod(0o600)
            demo.write_json(self.output / 'run.json', {'project': self.project, 'private_staging': str(self.staging), 'compose_file': str(self.staging / 'compose.json'), 'gateway_image': GATEWAY_IMAGE, 'code_image': code_image, 'example_image': example_image, 'model': model,
                'image_identities': image_ids, 'host_platform': '/'.join((os.uname().sysname, os.uname().machine)), 'credential_source': 'gateway-files', 'fixture': fixture, 'github_repository': github_repository})
        except BaseException:
            shutil.rmtree(self.staging)
            demo.write_json(self.output / 'validation.json', {'status': 'failed', 'error': 'deployment setup failed', 'cleanup': 'passed'})
            raise

    def compose(self, *args, **kwargs):
        kwargs.setdefault('capture_output', True)
        kwargs.setdefault('text', True)
        kwargs.setdefault('timeout', 30)
        if args and args[0] == 'run':
            args = (args[0], '--pull', 'never', *args[1:])
        return subprocess.run(['docker', 'compose', '-p', self.project, '-f', str(self.staging / 'compose.json'), *args], **kwargs)

    def start(self):
        validation = self.compose('run', '--rm', '--no-deps', 'agentgateway', '--validate-only', '-f', '/gateway/gateway.json')
        if validation.returncode:
            raise ValueError('gateway configuration validation failed')
        result = self.compose('up', '-d', '--pull', 'never', 'agentgateway', *(['upstream'] if self.fixture else []))
        if result.returncode:
            raise ValueError('gateway startup failed: ' + result.stderr[-1000:])
        script = '''import time,urllib.request,urllib.error,ssl
ctx=ssl.create_default_context(cafile='/run/ca.pem')
for i in range(60):
 try:
  urllib.request.urlopen('https://agentgateway:8443/anthropic/v1/messages',context=ctx,timeout=1)
 except urllib.error.HTTPError:
  break
 except (OSError,urllib.error.URLError):
  time.sleep(.25)
else:
 raise SystemExit('gateway readiness timed out')
'''
        ready = self.compose('run', '--rm', '--no-deps', '-T', 'probe', '-', input=script)
        if ready.returncode:
            raise ValueError('gateway readiness failed')
        inventory = self.compose('ps', '-q', 'agentgateway')
        container = inventory.stdout.strip()
        if inventory.returncode or not re.fullmatch(r'[a-f0-9]{12,64}', container):
            raise ValueError('cannot identify owned gateway container')
        sample = subprocess.run(['docker', 'stats', '--no-stream', '--format', '{{json .}}', container], capture_output=True, text=True, timeout=10)
        if sample.returncode == 0:
            (self.output / 'resources.jsonl').write_text(sample.stdout)

    def run(self, timeout=180):
        started = time.monotonic()
        for service, args, output, prompt in (
            ('code', ['--cwd', '/workspace', '--transcript-dir', '/artifacts', '--json', '--verbose'], self.output, demo.PROMPT),
            ('example', ['-mode', 'count', '-cwd', '/workspace'], self.output / 'count', ''),
            ('example', ['-mode', 'report', '-cwd', '/workspace', '-transcript-dir', '/artifacts'], self.output / 'combined',
                demo.PROMPT + '\nAlso invoke github_repository and report its full name, private status and default branch.')):
            result = self.compose('run', '--rm', '--no-deps', '-T', service, *args, input=prompt, timeout=max(.01, timeout - (time.monotonic() - started)))
            if service == 'example' and args[1] == 'count':
                (self.output / 'count.json').write_text(result.stdout)
                (self.output / 'count-stderr.log').write_text(result.stderr)
            else:
                (output / 'result.json').write_text(result.stdout)
                (output / 'stderr.log').write_text(result.stderr)
            if result.returncode:
                raise ValueError(service + ' workload failed')
        ordinary = demo.validate(self.output, container_workspace='/workspace')
        combined = self.output / 'combined'
        (combined / 'workspace').symlink_to(self.output / 'workspace', target_is_directory=True)
        enhanced = demo.validate(combined, container_workspace='/workspace', extra_tools={'github_repository'})
        count = json.loads((self.output / 'count.json').read_text())
        if not count.get('known') or count.get('tokens', -1) < 0:
            raise ValueError('native counting evidence is invalid')
        verify_github(combined, self.repository)
        return {'status': 'passed', 'repository': ordinary, 'combined': enhanced, 'count': count}

    def close(self):
        if self.closed:
            return
        try:
            result = self.compose('down', '--remove-orphans', '--volumes')
            if result.returncode:
                raise ValueError('Compose cleanup returned failure')
            shutil.rmtree(self.staging)
        except (OSError, ValueError, subprocess.SubprocessError):
            demo.write_json(self.output / 'cleanup.json', {'status': 'failed', 'project': self.project, 'compose_file': str(self.staging / 'compose.json')})
            raise ValueError('cleanup failed; run docker compose -p ' + self.project + ' -f ' + str(self.staging / 'compose.json') + ' down --remove-orphans --volumes')
        self.closed = True

    def __enter__(self):
        try:
            self.start()
        except BaseException:
            self.close()
            raise
        return self

    def __exit__(self, *_):
        self.close()


def run_demo(code_image, example_image, model, anthropic_key_file, github_token_file, github_repository, output, timeout=180, *, fixture=False):
    if timeout <= 0:
        raise ValueError('timeout must be positive')
    started = time.monotonic()
    validation = {'status': 'failed'}
    deployment = Deployment(output, code_image, example_image, model, anthropic_key_file, github_token_file, github_repository, fixture=fixture)
    try:
        with deployment:
            validation = deployment.run(max(.01, timeout - (time.monotonic() - started)))
        for directory in (deployment.output, deployment.output / 'combined'):
            (directory / 'report.md').write_text(json.loads((directory / 'result.json').read_text())['text'] + '\n')
    except BaseException:
        validation = {'status': 'failed', 'error': 'deployment failed; inspect workload evidence and cleanup status'}
        raise
    finally:
        validation['cleanup'] = 'passed' if deployment.closed else 'failed'
        validation['elapsed_seconds'] = round(time.monotonic() - started, 3)
        demo.write_json(Path(output) / 'validation.json', validation)
    return validation


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--code-image', required=True)
    parser.add_argument('--example-image', required=True)
    parser.add_argument('--model', required=True)
    parser.add_argument('--anthropic-key-file', type=Path, required=True)
    parser.add_argument('--github-token-file', type=Path, required=True)
    parser.add_argument('--github-repository', required=True)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--timeout', type=float, default=180)
    args = parser.parse_args()
    if os.environ.get('ZENLOOP_LIVE_TESTS') != '1':
        parser.error('set ZENLOOP_LIVE_TESTS=1 to enable paid inference')
    try:
        print(json.dumps(run_demo(**vars(args)), indent=2))
    except (OSError, ValueError, subprocess.SubprocessError):
        print('Agentgateway demo failed; inspect output/validation.json and workload evidence.', file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
