#!/usr/bin/env python3
"""Provision a disposable, synthetic-only OpenShell Docker qualification environment."""
import argparse
import contextlib
import http.server
import importlib.util
import json
import os
from pathlib import Path
import select
import shutil
import socket
import ssl
import subprocess
import tempfile
import threading
import time
import types

ROOT = Path(__file__).resolve().parents[3]


def free_port():
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


def qualify(cli, gateway_binary, openssl, measurements=None):
    with contextlib.ExitStack() as resources:
        stage = Path(tempfile.mkdtemp(prefix='zenloop-openshell-test-'))
        retain_stage = [False]
        resources.callback(lambda: shutil.rmtree(stage) if stage.exists() and not retain_stage[0] else None)
        def certificate(*args):
            subprocess.run([openssl, *args], check=True, capture_output=True, timeout=20)
        certificate('req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', str(stage/'ca.key'),
                    '-out', str(stage/'ca.crt'), '-days', '1', '-subj', '/CN=Zenloop fixture CA')
        for name, subject, extension in (
            ('server', '/CN=localhost', 'subjectAltName=DNS:localhost,IP:127.0.0.1,DNS:host.docker.internal\nextendedKeyUsage=serverAuth'),
            ('client', '/CN=qualification/OU=operator', 'extendedKeyUsage=clientAuth')):
            certificate('req', '-newkey', 'rsa:2048', '-nodes', '-keyout', str(stage/(name+'.key')),
                        '-out', str(stage/(name+'.csr')), '-subj', subject)
            (stage/'extension').write_text(extension+'\n')
            certificate('x509', '-req', '-in', str(stage/(name+'.csr')), '-CA', str(stage/'ca.crt'),
                        '-CAkey', str(stage/'ca.key'), '-CAcreateserial', '-out', str(stage/(name+'.crt')),
                        '-days', '1', '-extfile', str(stage/'extension'))
        certificate('genpkey', '-algorithm', 'ED25519', '-out', str(stage/'signing.key'))
        certificate('pkey', '-in', str(stage/'signing.key'), '-pubout', '-out', str(stage/'signing.pub'))
        (stage/'kid').write_text('qualification')
        (stage/'anthropic-key').write_text('synthetic-anthropic-never-use-live')
        (stage/'github-key').write_text('synthetic-github-never-use-live')
        (stage/'requests.jsonl').touch()
        env = {key:value for key,value in os.environ.items() if not key.startswith('OPENSHELL_')}
        env.update(XDG_CONFIG_HOME=str(stage/'config'), XDG_STATE_HOME=str(stage/'state'), XDG_DATA_HOME=str(stage/'data'))
        mtls = stage/'config/openshell/gateways/zenloop-qualification/mtls'
        mtls.mkdir(parents=True)
        for source, target in (('ca.crt','ca.crt'), ('client.crt','tls.crt'), ('client.key','tls.key')):
            shutil.copyfile(stage/source, mtls/target)
        spec = importlib.util.spec_from_file_location('native_fixture', ROOT/'code/examples/deployment/agentgateway/upstream.py')
        fixture = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(fixture)
        def read_data(name):
            lines = (ROOT/'code/examples/deployment/repository'/name).read_text().splitlines()
            return {'path':'/workspace/'+name, 'text':''.join(f'{i}: {line}\n' for i,line in enumerate(lines,1)),
                    'start_line':1,'end_line':len(lines),'truncated':False,'next_line':None,'next_cursor':None}
        fixture.read_data = read_data
        options = types.SimpleNamespace(anthropic_key_file=str(stage/'anthropic-key'), github_token_file=str(stage/'github-key'),
            evidence=str(stage/'requests.jsonl'), repository='fixture/private', anthropic_auth='bearer')
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(stage/'server.crt', stage/'server.key')
        servers = []
        for _ in range(2):
            server = http.server.ThreadingHTTPServer(('0.0.0.0',0), fixture.handler(options))
            resources.callback(server.server_close)
            server.daemon_threads = True
            server.socket = tls.wrap_socket(server.socket, server_side=True)
            servers.append(server)
        ports = {server.server_port for server in servers}
        class Connect(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_args): pass
            def do_CONNECT(self):
                try:
                    self.tunnel()
                except (OSError, ValueError):
                    self.close_connection = True
            def tunnel(self):
                host, separator, port = self.path.rpartition(':')
                if separator != ':' or host != 'host.docker.internal' or not port.isdigit() or int(port) not in ports:
                    self.send_error(403); return
                with socket.create_connection(('127.0.0.1',int(port)), timeout=5) as upstream:
                    self.send_response(200); self.end_headers()
                    self.connection.settimeout(10)
                    while True:
                        readable, _, _ = select.select([self.connection, upstream], [], [], 15)
                        if not readable: return
                        for source in readable:
                            data = source.recv(65536)
                            if not data: return
                            (upstream if source is self.connection else self.connection).sendall(data)
        proxy = http.server.ThreadingHTTPServer(('0.0.0.0',0), Connect)
        resources.callback(proxy.server_close)
        proxy.daemon_threads = True
        servers.append(proxy)
        for server in servers:
            threading.Thread(target=server.serve_forever,daemon=True).start()
            resources.callback(server.shutdown)
        gateway_port = free_port()
        docker_socket = subprocess.run(['docker','context','inspect','--format','{{.Endpoints.docker.Host}}'],check=True,
            capture_output=True,text=True,timeout=10).stdout.strip().removeprefix('unix://')
        config = stage/'gateway.toml'
        config.write_text(f'''[openshell]
version=2
[openshell.gateway]
name="zenloop-qualification"
compute_driver="docker"
guest_tls_ca="{stage}/ca.crt"
[openshell.gateway.auth]
allow_unauthenticated_users=false
[openshell.gateway.tls]
cert_path="{stage}/server.crt"
key_path="{stage}/server.key"
client_ca_path="{stage}/ca.crt"
[openshell.gateway.mtls_auth]
enabled=true
operator_enabled=true
[openshell.gateway.gateway_jwt]
signing_key_path="{stage}/signing.key"
public_key_path="{stage}/signing.pub"
kid_path="{stage}/kid"
gateway_id="zenloop-qualification"
[openshell.drivers.docker]
socket_path="{docker_socket}"
supervisor_network_mode="bridge"
supervisor_image="ghcr.io/nvidia/openshell/supervisor@sha256:ce859a7d77ee515d3fe0b3c7dc61286516f402eb1d25c761d806d9ae5ed96c0b"
sandbox_runtime_image="ghcr.io/nvidia/openshell/sandbox@sha256:1038eb5c1f191fa3c34684fd7041b891c78ec570979d487f36e06e08f91bfb63"
https_proxy="http://host.docker.internal:{proxy.server_port}"
proxy_connect_by_hostname=true
proxy_ca_bundle="{stage}/ca.crt"
''')
        with (stage/'gateway.log').open('w') as log:
            gateway = subprocess.Popen([gateway_binary,'--config',str(config),'--port',str(gateway_port)],env=env,stdout=log,stderr=log)
            try:
                for _ in range(100):
                    if gateway.poll() is not None:
                        raise RuntimeError('synthetic gateway startup failed: '+(stage/'gateway.log').read_text()[-1500:])
                    try:
                        with socket.create_connection(('127.0.0.1',gateway_port),timeout=.2): break
                    except OSError: time.sleep(.1)
                subprocess.run([cli,'gateway','add',f'https://127.0.0.1:{gateway_port}','--local','--name','zenloop-qualification'],
                    env=env,check=True,capture_output=True,timeout=15)
                env.update(ZENLOOP_OPENSHELL_TESTS='1', ZENLOOP_BINARY=cli,
                    ZENLOOP_OPENSHELL_GATEWAY='zenloop-qualification', ZENLOOP_OPENSHELL_GATEWAY_CONFIG=str(config),
                    ZENLOOP_OPENSHELL_ANTHROPIC_URL=f'https://host.docker.internal:{servers[0].server_port}',
                    ZENLOOP_OPENSHELL_GITHUB_URL=f'https://host.docker.internal:{servers[1].server_port}/repos/fixture/private',
                    ZENLOOP_OPENSHELL_ANTHROPIC_KEY_FILE=str(stage/'anthropic-key'),
                    ZENLOOP_OPENSHELL_GITHUB_TOKEN_FILE=str(stage/'github-key'), ZENLOOP_OPENSHELL_EVIDENCE=str(stage/'requests.jsonl'))
                result = subprocess.run([os.sys.executable,'-m','unittest','discover','-s','code/examples/deployment','-p','test_openshell_demo.py','-v'],
                    cwd=ROOT,env=env,timeout=600)
                if measurements is not None:
                    sample = subprocess.run(['ps','-p',str(gateway.pid),'-o','rss=,time='],capture_output=True,text=True,timeout=5)
                    values = sample.stdout.split()
                    measurements.append({'component':'owned gateway','rss_kib':int(values[0]),'cpu_time':values[1]} if sample.returncode == 0 and len(values) == 2 else {'component':'owned gateway','status':'unavailable'})
                if result.returncode:
                    print('Synthetic upstream observations:',(stage/'requests.jsonl').read_text()[-2500:])
                return result.returncode
            finally:
                retain_stage[0] = True
                recovered = True
                for kind in ('sandbox', 'provider'):
                    try:
                        listing = subprocess.run([cli,'--gateway','zenloop-qualification',kind,'list','--names'],
                            env=env,capture_output=True,text=True,timeout=20,check=True)
                        for name in listing.stdout.splitlines():
                            if name.strip():
                                subprocess.run([cli,'--gateway','zenloop-qualification',kind,'delete',name.strip()],
                                    env=env,capture_output=True,timeout=30,check=True)
                    except (OSError,subprocess.SubprocessError):
                        recovered = False
                gateway.terminate()
                try: gateway.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    gateway.kill();gateway.wait(timeout=10)
                if recovered:
                    shutil.rmtree(stage)
                    retain_stage[0] = False
                else:
                    retain_stage[0] = True
                    print('Cleanup incomplete; private synthetic gateway state retained:', stage)
                    raise RuntimeError('isolated OpenShell cleanup failed')



if __name__ == '__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--openshell',required=True)
    parser.add_argument('--gateway-binary',required=True)
    parser.add_argument('--openssl',default='openssl')
    parser.add_argument('--output',type=Path,default=ROOT/'bin/deployment-openshell/qualification.json')
    args=parser.parse_args()
    started=time.monotonic()
    evidence={'version':'0.1.6','platform':'/'.join((os.uname().sysname,os.uname().machine)),
              'paid_calls':False,'result':'failed','resources':[],'unqualified':['external IPv4/IPv6 and DNS exfiltration','expired gateway certificate','live upstream compatibility']}
    try:
        result=qualify(str(Path(args.openshell).resolve()),str(Path(args.gateway_binary).resolve()),args.openssl,evidence['resources'])
        evidence['result']='passed' if result == 0 else 'failed'
        evidence['suite']='test_openshell_demo.py: ordinary and real Docker runtime cases'
    finally:
        evidence['elapsed_seconds']=round(time.monotonic()-started,3)
        args.output.parent.mkdir(parents=True,exist_ok=True)
        args.output.write_text(json.dumps(evidence,indent=2)+'\n')
    raise SystemExit(result)
