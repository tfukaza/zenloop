#!/usr/bin/env python3
"""Measure native tracing client CPU/RSS against a separate synthetic OTLP receiver."""
import argparse
import json
import os
from pathlib import Path
import socket
import select
import statistics
import subprocess
import tempfile
import time

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('--output', type=Path, default=Path('/tmp/zenloop-tracing-benchmark-results.json'))
parser.add_argument('--seconds', type=float, default=2)
parser.add_argument('--samples', type=int, default=3)
parser.add_argument('--outage-only', action='store_true')
args = parser.parse_args()
root = Path(__file__).resolve().parent.parent
rows = []
with tempfile.TemporaryDirectory(prefix='zenloop-tracing-benchmark-') as temporary:
    binary = str(Path(temporary) / 'benchmark')
    subprocess.run(['go', 'build', '-o', binary, './examples/tracing/benchmark'], cwd=root, check=True, timeout=120)
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        port = sock.getsockname()[1]
    for status in ([503] if args.outage_only else [200, 503]):
        receiver = subprocess.Popen([binary, '-receiver', f'127.0.0.1:{port}', '-receiver-status', str(status)])
        try:
            deadline = time.monotonic() + 10
            while True:
                try:
                    with socket.create_connection(('127.0.0.1', port), timeout=.2):
                        break
                except OSError:
                    if time.monotonic() > deadline:
                        raise RuntimeError('test receiver did not start')
                    time.sleep(.05)
            env = dict(os.environ, OTEL_EXPORTER_OTLP_ENDPOINT=f'http://127.0.0.1:{port}',
                       OTEL_METRIC_EXPORT_INTERVAL='1000', OTEL_EXPORTER_OTLP_TIMEOUT='1000')
            scenarios = [(rate, mode, 0) for rate in [0, 100, 1000] for mode in ['disabled', 'json', 'otel', 'both']]
            scenarios += [(1000, 'both', 4096)]
            if status != 200:
                scenarios = [(1000, 'both', 0), (1000, 'both', 4096)]
            for rate, mode, payload in scenarios:
                for sample in range(args.samples):
                    command = [binary, '-mode', mode, '-rate', str(rate), '-seconds', str(args.seconds),
                               '-payload-bytes', str(payload)]
                    if status != 200:
                        command += ['-allow-export-errors']
                    with tempfile.TemporaryFile(mode='w+') as errors:
                        proc = subprocess.Popen(command, env=env, stdout=subprocess.PIPE, stderr=errors, text=True)
                        try:
                            if not select.select([proc.stdout], [], [], 10)[0]:
                                raise RuntimeError("benchmark readiness exceeded deadline")
                            ready = proc.stdout.readline()
                            if not ready.startswith('READY'):
                                raise RuntimeError('benchmark failed before readiness: ' + ready)
                            resident = []
                            deadline = time.monotonic() + args.seconds + 25
                            while proc.poll() is None:
                                if time.monotonic() > deadline:
                                    raise RuntimeError('benchmark exceeded bounded runtime')
                                result = subprocess.run(['ps', '-o', 'rss=', '-p', str(proc.pid)], capture_output=True, text=True, check=False)
                                if result.stdout.strip():
                                    resident.append(int(result.stdout.strip()) / 1024)
                                time.sleep(.1)
                            output = proc.stdout.read()
                            if proc.returncode:
                                errors.seek(0)
                                raise RuntimeError(errors.read())
                            row = json.loads(output)
                            row.update(sample=sample, receiver_status=status,
                                       rss_median_mib=statistics.median(resident), rss_peak_mib=max(resident))
                            rows.append(row)
                            args.output.write_text(json.dumps(rows, indent=2) + '\n')
                            print(json.dumps(row), flush=True)
                        finally:
                            if proc.poll() is None:
                                proc.kill()
                            proc.wait(timeout=5)
        finally:
            receiver.terminate()
            receiver.wait(timeout=5)
