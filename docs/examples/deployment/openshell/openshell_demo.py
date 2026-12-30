#!/usr/bin/env python3
"""Run the deployment demonstrations on an existing authenticated OpenShell gateway."""
import argparse
import json
import hashlib
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlsplit
import uuid

from ..agentgateway.agentgateway_demo import verify_github
from ..local_keychain import repository_demo as demo

VERSION = '0.1.6'
BUNDLE = Path(__file__).resolve().parent


def profile(name, kind, endpoint, repository):
    url = urlsplit(endpoint)
    if url.scheme != 'https' or not url.hostname or url.username or url.password or '?' in endpoint or '#' in endpoint or '%' in endpoint:
        raise ValueError('provider endpoints require fixed HTTPS URLs')
    anthropic = kind == 'anthropic'
    paths = ['/v1/messages', '/v1/messages/count_tokens'] if anthropic else ['/repos/' + repository]
    if not anthropic and not url.path.endswith('/repos/' + repository):
        raise ValueError('GitHub endpoint must name the configured repository')
    prefix = url.path.rstrip('/') if anthropic else url.path.removesuffix('/repos/' + repository)
    return {'id': name, 'display_name': name, 'description': 'Scoped ZenLoop deployment demo',
            'category': 'inference' if anthropic else 'source_control',
            'inference_capable': anthropic,
            'credentials': [{'name': 'token', 'required': True, 'description': 'Gateway-owned credential',
                             'env_vars': ['ANTHROPIC_API_KEY' if anthropic else 'ZENLOOP_GITHUB_TOKEN'],
                             'auth_style': 'bearer', 'header_name': 'authorization'}],
            'endpoints': [{'host': url.hostname, 'port': url.port or 443, 'protocol': 'rest',
                           'enforcement': 'enforce', 'rules': [{'allow': {'method': 'POST' if anthropic else 'GET', 'path': prefix + p}} for p in paths]}],
            'binaries': ['/usr/local/bin/zlc', '/usr/local/bin/workload']}


class Deployment:
    def __init__(self, openshell, gateway, code_image, example_image, model, anthropic_key_file,
                 github_token_file, github_repository, output, *, fixture=None, gateway_config=None):
        if not re.fullmatch(r'[a-zA-Z0-9_-]+', gateway) or not model.strip():
            raise ValueError('a named gateway and explicit model are required')
        if not re.fullmatch(r'[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+', github_repository) or any(p in ('.', '..') for p in github_repository.split('/')):
            raise ValueError('repository must be OWNER/REPO')
        self.output = Path(output).resolve()
        if self.output.exists():
            raise FileExistsError('output already exists')
        self.secrets = []
        for path in (anthropic_key_file, github_token_file):
            value = Path(path).read_text().strip()
            if not value or any(ord(c) < 33 or ord(c) > 126 for c in value):
                raise ValueError('credential file requires a printable nonempty token')
            self.secrets.append(value)
        self.gateway_config = Path(gateway_config) if gateway_config else None
        self.openshell, self.gateway = str(openshell), gateway
        self.code_image, self.example_image, self.model = code_image, example_image, model
        self.repository = github_repository
        self.anthropic_url = fixture['anthropic_url'] if fixture else 'https://api.anthropic.com'
        self.github_url = fixture['github_url'] if fixture else 'https://api.github.com/repos/' + github_repository
        self.prefix = 'zl-' + uuid.uuid4().hex[:8]
        self.owned = []
        self.closed = False
        self.staging = None

    def command(self, *args, credential=None, input=None, timeout=30):
        env = {k: v for k, v in os.environ.items() if k not in ('ANTHROPIC_API_KEY', 'CLAUDE_API_KEY', 'GITHUB_TOKEN', 'GH_TOKEN', 'ZENLOOP_GITHUB_TOKEN') and v not in self.secrets}
        for key in ('OPENSHELL_GATEWAY_ENDPOINT', 'OPENSHELL_GATEWAY_INSECURE', 'OPENSHELL_SANDBOX_POLICY', 'OPENSHELL_WORKSPACE'):
            env.pop(key, None)
        if credential:
            env[credential[0]] = credential[1]
        result = subprocess.run([self.openshell, '--gateway', self.gateway, '--color', 'never', *args],
                                input=input, capture_output=True, text=True, env=env, timeout=timeout)
        if result.returncode:
            if self.output.exists() and args[:2] in (('sandbox', 'exec'), ('sandbox', 'download'), ('sandbox', 'upload')):
                for label, value in (('stdout', result.stdout), ('stderr', result.stderr)):
                    for secret in self.secrets:
                        value = value.replace(secret, '[redacted]')
                    (self.output / ('failed-' + args[1] + '-' + label + '.log')).write_text(value)
            raise ValueError('OpenShell operation failed: ' + ' '.join(args[:2]))
        return result

    def preflight(self):
        try:
            import tomllib
        except ModuleNotFoundError:
            raise ValueError('Python 3.11 or newer is required') from None
        if self.gateway_config is None:
            raise ValueError('operator-owned gateway configuration required')
        raw_config = self.gateway_config.read_bytes()
        try:
            settings = tomllib.loads(raw_config.decode())['openshell']
            gateway = settings.get('gateway', {})
            tls = gateway.get('tls', {})
            launch_auth = gateway.get('gateway_jwt', {})
            launch_configured = all(launch_auth.get(k) for k in ('signing_key_path', 'public_key_path', 'kid_path', 'gateway_id'))
            tls_configured = not gateway.get('disable_tls', False) and all(tls.get(k) for k in ('cert_path', 'key_path', 'client_ca_path'))
            mtls = gateway.get('mtls_auth', {})
            mtls_required = mtls.get('enabled') and mtls.get('operator_enabled') and not gateway.get('auth', {}).get('allow_unauthenticated_users', False)
            docker_bridge = gateway.get('compute_driver') == 'docker' and settings.get('drivers', {}).get('docker', {}).get('supervisor_network_mode') == 'bridge'
            if settings.get('version') != 2 or not all((launch_configured, tls_configured, mtls_required, docker_bridge)):
                raise ValueError('required gateway controls are missing')
        except (KeyError, AttributeError, TypeError, ValueError):
            raise ValueError('valid schema2 TLS/mTLS Docker bridge gateway configuration with launch keys required') from None
        version = self.command('--version').stdout
        if not re.search(r'\b0\.1\.6\b', version):
            raise ValueError('OpenShell CLI v0.1.6 required')
        status = json.loads(self.command('status', '-o', 'json').stdout)
        if status.get('status') != 'connected' or status.get('authentication', {}).get('status') != 'authenticated' or not status.get('server', '').startswith('https://') or status.get('version', '').lstrip('v') != VERSION:
            raise ValueError('authenticated TLS gateway v0.1.6 required')
        info = json.loads(self.command('gateway', 'info', '-o', 'json').stdout)
        if [d.get('name') for d in info.get('compute_drivers', [])] != ['docker']:
            raise ValueError('dedicated Docker gateway required')
        self.metadata = {'gateway': self.gateway, 'version': VERSION, 'driver': 'docker', 'host_platform': '/'.join((os.uname().sysname, os.uname().machine)), 'code_image': self.code_image, 'example_image': self.example_image, 'model': self.model, 'resources': [], 'gateway_config_sha256': hashlib.sha256(raw_config).hexdigest()}

    def start(self):
        self.preflight()
        demo.prepare(self.output, self.model, source='env', base_url=self.anthropic_url if self.anthropic_url != 'https://api.anthropic.com' else None)
        config = self.output / 'workspace/.zenloop/config.yaml'
        cfg = json.loads(config.read_text())
        cfg['session']['clients']['anthropic']['connection']['credential']['variable'] = 'ANTHROPIC_API_KEY'
        demo.write_json(config, cfg)
        self.staging = Path(tempfile.mkdtemp(prefix=self.prefix + '-'))
        demo.write_json(self.output / 'run.json', self.metadata)
        for kind, endpoint, secret in zip(('anthropic', 'github'), (self.anthropic_url, self.github_url), self.secrets):
            name = self.prefix + '-' + kind
            path = self.staging / (kind + '.json')
            demo.write_json(path, profile(name, kind, endpoint, self.repository))
            self.command('profile', 'lint', '-f', str(path))
            # Track an attempted create too: a failed RPC may have created the object.
            self.owned.append(('profile', name))
            self.record()
            self.command('profile', 'import', '-f', str(path))
            self.owned.append(('provider', name))
            self.record()
            variable = 'ANTHROPIC_API_KEY' if kind == 'anthropic' else 'ZENLOOP_GITHUB_TOKEN'
            self.command('provider', 'create', '--name', name, '--type', name, '--credential', variable, credential=(variable, secret))
        for suffix, image in (('code', self.code_image), ('example', self.example_image)):
            name = self.prefix + '-' + suffix
            self.owned.append(('sandbox', name))
            self.record()
            self.command('sandbox', 'create', '--name', name, '--from', image, '--provider', self.prefix + '-anthropic', '--provider', self.prefix + '-github', '--policy', str(BUNDLE / 'policy.json'), '--approval-mode', 'manual', '--no-auto-providers', '--detach', '--', '/bin/sleep', 'infinity', timeout=120)
            self.command('sandbox', 'exec', name, '--no-login-shell', '--', '/bin/mkdir', '-p', '/workspace/.zenloop', '/workspace/.zenloop-artifacts', timeout=30)
            for source in sorted((self.output / 'workspace').rglob('*')):
                if source.is_file():
                    remote = '/workspace/' + source.relative_to(self.output / 'workspace').as_posix()
                    self.command('sandbox', 'upload', '--no-git-ignore', name, str(source), remote, timeout=60)

    def record(self):
        self.metadata['resources'] = self.owned
        self.metadata['private_staging'] = str(self.staging)
        demo.write_json(self.output / 'run.json', self.metadata)

    def execute(self, sandbox, command, prompt='', timeout=180, extra_env=()):
        args = ['sandbox', 'exec', sandbox, '--no-tty', '--no-login-shell', '--timeout', str(max(1, int(timeout)))]
        for item in extra_env:
            args += ['--env', item]
        return self.command(*args, '--', *command, input=prompt, timeout=timeout + 5)

    def run(self, timeout=180):
        started = time.monotonic()
        remaining = lambda: max(.01, timeout - (time.monotonic() - started))
        ordinary = self.execute(self.prefix + '-code', ['/usr/local/bin/zlc', '--cwd', '/workspace', '--transcript-dir', '/workspace/.zenloop-artifacts', '--json', '--verbose'], demo.PROMPT, remaining())
        (self.output / 'result.json').write_text(ordinary.stdout)
        (self.output / 'stderr.log').write_text(ordinary.stderr)
        self.command('sandbox', 'download', self.prefix + '-code', '/workspace/.zenloop-artifacts', str(self.output / 'transcripts'), timeout=60)
        count = self.execute(self.prefix + '-example', ['/usr/local/bin/workload', '-mode', 'count', '-cwd', '/workspace'], timeout=remaining())
        demo.write_json(self.output / 'count.json', json.loads(count.stdout))
        combined = self.output / 'combined'
        combined.mkdir()
        result = self.execute(self.prefix + '-example', ['/usr/local/bin/workload', '-mode', 'report', '-cwd', '/workspace', '-transcript-dir', '/workspace/.zenloop-artifacts'], demo.PROMPT + '\nAlso invoke github_repository and report its full name, private status and default branch.', remaining(), ('ZENLOOP_GITHUB_URL=' + self.github_url, 'ZENLOOP_GITHUB_REPOSITORY=' + self.repository))
        (combined / 'result.json').write_text(result.stdout)
        (combined / 'stderr.log').write_text(result.stderr)
        self.command('sandbox', 'download', self.prefix + '-example', '/workspace/.zenloop-artifacts', str(combined / 'transcripts'), timeout=60)
        for suffix in ('code', 'example'):
            self.command('sandbox', 'exec', self.prefix + '-' + suffix, '--no-login-shell', '--', '/bin/rm', '-rf', '/workspace/.zenloop-artifacts')
        # Download the actual workspace so model writes cannot evade fixture validation.
        shutil.rmtree(self.output / 'workspace')
        self.command('sandbox', 'download', self.prefix + '-code', '/workspace', str(self.output / 'workspace'), timeout=60)
        self.command('sandbox', 'download', self.prefix + '-example', '/workspace', str(combined / 'workspace'), timeout=60)
        checks = [demo.validate(self.output, container_workspace='/workspace'), demo.validate(combined, container_workspace='/workspace', extra_tools={'github_repository'})]
        verify_github(combined, self.repository)
        counted = json.loads(count.stdout)
        if not counted.get('known') or counted.get('tokens', -1) < 0:
            raise ValueError('native count failed')
        for path in self.output.rglob('*'):
            if path.is_file() and any(secret.encode() in path.read_bytes() for secret in self.secrets):
                raise ValueError('upstream credential found in artifacts')
        return {'status': 'passed', 'reports': checks, 'count': counted}

    def close(self):
        errors = []
        for kind, name in reversed(self.owned):
            try:
                self.command(kind, 'delete', name)
            except (OSError, ValueError, subprocess.SubprocessError):
                errors.append((kind, name))
        self.owned = list(reversed(errors))
        if errors:
            demo.write_json(self.output / 'cleanup.json', {'status': 'failed', 'gateway': self.gateway, 'resources': errors, 'private_staging': str(self.staging)})
            raise ValueError('cleanup failed; inspect cleanup.json')
        if self.staging:
            try:
                shutil.rmtree(self.staging)
            except OSError:
                demo.write_json(self.output / 'cleanup.json', {'status': 'failed', 'gateway': self.gateway, 'resources': [], 'private_staging': str(self.staging)})
                raise
        self.closed = True


def run_demo(openshell, gateway, code_image, example_image, model, anthropic_key_file, github_token_file, github_repository, output, timeout=180, *, fixture=None, gateway_config=None):
    if timeout <= 0:
        raise ValueError('positive timeout required')
    deployment = Deployment(openshell, gateway, code_image, example_image, model, anthropic_key_file, github_token_file, github_repository, output, fixture=fixture, gateway_config=gateway_config)
    validation = {'status': 'failed'}
    started = time.monotonic()
    try:
        deployment.start()
        validation = deployment.run(timeout)
    except BaseException:
        validation = {'status': 'failed', 'error': 'deployment failed'}
        raise
    finally:
        try:
            deployment.close()
            if validation['status'] == 'passed':
                for directory in (deployment.output, deployment.output / 'combined'):
                    (directory / 'report.md').write_text(json.loads((directory / 'result.json').read_text())['text'] + '\n')
        except BaseException:
            validation = {'status': 'failed', 'error': 'cleanup failed'}
            raise
        finally:
            if deployment.output.exists():
                validation['cleanup'] = 'passed' if deployment.closed else 'failed'
                validation['elapsed_seconds'] = round(time.monotonic() - started, 3)
                demo.write_json(deployment.output / 'validation.json', validation)
    return validation


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--openshell', default='openshell')
    parser.add_argument('--gateway-config', required=True, type=Path)
    for name in ('gateway', 'code-image', 'example-image', 'model', 'github-repository'):
        parser.add_argument('--' + name, required=True)
    for name in ('anthropic-key-file', 'github-token-file', 'output'):
        parser.add_argument('--' + name, required=True, type=Path)
    parser.add_argument('--timeout', type=float, default=180)
    args = parser.parse_args()
    if os.environ.get('ZENLOOP_LIVE_TESTS') != '1':
        parser.error('set ZENLOOP_LIVE_TESTS=1 to enable paid inference')
    try:
        print(json.dumps(run_demo(**vars(args)), indent=2))
    except (OSError, ValueError, subprocess.SubprocessError):
        print('OpenShell demo failed; inspect validation and cleanup evidence.', file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
