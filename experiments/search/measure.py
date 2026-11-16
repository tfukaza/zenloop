#!/usr/bin/env python3
"""Fresh-process Search SDK workloads; deterministic, local, report-only resources."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import math
import platform
import sys
import select
import statistics
import subprocess
import threading
import time

import psutil


class Protocol:
    def __init__(self, process, row):
        self.process = process
        self.pending = bytearray()
        self.raw = row.setdefault('stdout_lines', [])

    def line(self, timeout=60):
        deadline = time.monotonic() + timeout
        while b'\n' not in self.pending:
            remaining = deadline - time.monotonic()
            if remaining <= 0 or not select.select([self.process.stdout], [], [], remaining)[0]:
                raise RuntimeError('worker protocol timeout')
            chunk = os.read(self.process.stdout.fileno(), 4096)
            if not chunk:
                raise RuntimeError('worker closed stdout mid-protocol')
            self.pending.extend(chunk)
            if len(self.pending) > 65536:
                raise RuntimeError('oversized worker reply')
        data, _, rest = self.pending.partition(b'\n')
        self.pending = bytearray(rest)
        self.raw.append(data.decode('utf-8', errors='replace'))
        return json.loads(data)


def sample(process):
    cpu = process.cpu_times()
    try:
        io = process.io_counters()._asdict()
    except (AttributeError, NotImplementedError, psutil.AccessDenied):
        io = None
    return dict(created=process.create_time(), rss=process.memory_info().rss,
                cpu=cpu.user + cpu.system, io=io)


def trial(worker, fixture, agents, mode, directory):
    directory.mkdir()
    row = dict(agents=agents, mode=mode, valid=False)
    stderr = (directory / 'stderr.txt').open('w')
    try:
        process = subprocess.Popen([str(worker), '--dir', str(fixture), '--agents', str(agents), '--mode', mode],
                                   stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=stderr)
    except OSError as exc:
        row['error'] = str(exc)
        stderr.close()
        (directory / 'result.json').write_text(json.dumps(row, indent=2) + '\n')
        return row
    stop = threading.Event()
    samples, errors = [], []
    row['samples'] = samples
    row['observer_errors'] = errors
    protocol = Protocol(process, row)
    thread = None
    try:
        row['ready'] = ready = protocol.line()
        if ready != dict(kind='ready', agents=agents, mode=mode):
            raise RuntimeError('unexpected readiness')
        monitored = psutil.Process(process.pid)
        first = sample(monitored)
        samples.append(first)

        def monitor():
            while not stop.wait(.002):
                try:
                    current = sample(monitored)
                    if current['created'] != first['created']:
                        raise RuntimeError('worker PID reused')
                    samples.append(current)
                    if monitored.children(recursive=True):
                        raise RuntimeError('Go Search unexpectedly spawned a process')
                except psutil.NoSuchProcess:
                    return
                except Exception as exc:
                    errors.append(str(exc))
                    return

        thread = threading.Thread(target=monitor)
        thread.start()
        start = time.monotonic()
        process.stdin.write(b'{"kind":"run"}\n')
        process.stdin.flush()
        row['worker'] = result = protocol.line()
        if result.get('kind') != 'result' or result.get('agents') != agents or result.get('mode') != mode or result.get('valid') is not True:
            raise RuntimeError('unexpected result')
        for key, expected in [('model_calls', agents * 2), ('tool_calls', agents), ('logical_file_bytes', agents * 8 * (12000 * 21 + 7))]:
            if result.get(key) != expected:
                raise RuntimeError('wrong workload: ' + key)
        # Report the last live sample separately; exit counters may be unavailable.
        try:
            final = sample(monitored)
            if final['created'] != first['created']:
                raise RuntimeError('worker PID reused at final checkpoint')
            samples.append(final)
        except psutil.NoSuchProcess:
            pass
        process.wait(timeout=10)
        row['extra_stdout'] = process.stdout.read().decode('utf-8', errors='replace')
        if process.returncode or protocol.pending or row['extra_stdout']:
            raise RuntimeError('worker failure or unexpected stdout')
        row['wall_seconds_ready_to_exit'] = time.monotonic() - start
        stop.set()
        thread.join(timeout=5)
        if thread.is_alive():
            errors.append('observer did not stop')
        if errors:
            raise RuntimeError('; '.join(errors))
        high = result['high_water_rss_bytes']
        cpu = float(result['cpu_seconds'])
        if isinstance(high, bool) or not isinstance(high, int) or high <= 0 or not math.isfinite(cpu) or cpu < first['cpu']:
            raise RuntimeError('invalid resource counters')
        row['samples'] = samples
        row['sampled_peak_rss_bytes'] = max(s['rss'] for s in samples)
        row['peak_rss_bytes'] = max(row['sampled_peak_rss_bytes'], result['high_water_rss_bytes'])
        row['over_32mb_target'] = row['peak_rss_bytes'] > 32_000_000
        row['cpu_seconds_ready_to_worker_result'] = float(result['cpu_seconds']) - first['cpu']
        row['valid'] = True
    except Exception as exc:
        row['error'] = str(exc)
    finally:
        stop.set()
        if thread:
            thread.join(timeout=5)
        if process.poll() is None:
            process.kill()
            process.wait(timeout=10)
        for stream in [process.stdin, process.stdout]:
            stream.close()
        stderr.close()
        row['pending_stdout'] = protocol.pending.decode('utf-8', errors='replace')
        (directory / 'result.json').write_text(json.dumps(row, indent=2) + '\n')
    return row


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--worker', type=Path, required=True)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--repeats', type=int, default=3)
    args = parser.parse_args()
    if args.repeats < 1:
        parser.error('repeats must be positive')
    args.output.mkdir(parents=True, exist_ok=False)
    fixture = args.output.resolve() / 'fixture'
    fixture.mkdir()
    for i in range(8):
        (fixture / f'{i:03d}.txt').write_text('ordinary source line\n' * 12000 + 'needle\n')
    worker = args.worker.resolve()
    manifest = dict(worker=str(worker), build_info=subprocess.check_output(['go','version','-m',str(worker)], text=True), sha256=hashlib.sha256(worker.read_bytes()).hexdigest(),
                    psutil=psutil.__version__, platform=platform.platform(), architecture=platform.machine(), python=sys.version, runtime_environment={key: os.environ.get(key) for key in ['GOGC','GOMEMLIMIT','GOMAXPROCS','GOFLAGS']},
                    notes='SDK+builtin probe; no provider HTTP. CPU excludes startup, ends at worker result. HWM includes startup. OS I/O samples may miss final operations; unsupported counters are null. Warm cached files; logical bytes are not disk bytes.')
    (args.output / 'manifest.json').write_text(json.dumps(manifest, indent=2) + '\n')
    rows = []
    for repeat in range(args.repeats):
        for agents in [1, 4]:
            for mode in ['content', 'files', 'count']:
                rows.append(trial(worker, fixture, agents, mode, args.output / f'trial-{len(rows):03d}'))
                print(f'{len(rows)}: {agents} agents, {mode}: {rows[-1]["valid"]}', flush=True)
    groups = []
    for agents in [1, 4]:
        for mode in ['content', 'files', 'count']:
            selected = [r for r in rows if r['agents'] == agents and r['mode'] == mode and r['valid']]
            groups.append(dict(agents=agents, mode=mode, valid_trials=len(selected),
                               median_peak_rss_bytes=statistics.median(r['peak_rss_bytes'] for r in selected) if selected else None,
                               maximum_peak_rss_bytes=max((r['peak_rss_bytes'] for r in selected), default=None)))
    valid = all(r['valid'] for r in rows)
    (args.output / 'summary.json').write_text(json.dumps(dict(valid=valid, groups=groups, trials=rows), indent=2) + '\n')
    return 0 if valid else 1


if __name__ == '__main__':
    raise SystemExit(main())
