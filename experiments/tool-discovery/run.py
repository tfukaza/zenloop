"""Sequential, budgeted controller for the native SDK discovery experiment."""
import argparse
import hashlib
import itertools
import json
import math
import os
from pathlib import Path
import random
import statistics
import subprocess
import threading
import uuid

RATE_KEYS = ('input_per_million', 'cache_read_per_million',
             'cache_write_per_million', 'output_per_million')


def load_pricing(path):
    data = json.loads(Path(path).read_text())
    for key in ('model', 'currency', 'date', 'service_tier'):
        if not isinstance(data.get(key), str) or not data[key]:
            raise ValueError('pricing requires ' + key)
    if data['currency'] != 'USD':
        raise ValueError('budget and prices must be USD')
    for key in RATE_KEYS:
        value = data.get(key)
        if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value) or value < 0:
            raise ValueError('invalid price: ' + key)
    if data['input_per_million'] <= 0 or data['output_per_million'] <= 0:
        raise ValueError('paid input/output prices must be positive')
    return data


def schedule(repeats, seed):
    rng = random.Random(seed)
    fixtures = list(itertools.product((1, 8), (False, True), ('one', 'independent', 'dependent')))
    rng.shuffle(fixtures)
    jobs = []
    for repeat in range(repeats):
        for index, (matches, complex_schema, workflow) in enumerate(fixtures):
            # All four conditions remain adjacent; rotate orders to balance drift.
            conditions = list(itertools.product(('inline', 'describe'), (True, False)))
            offset = (repeat + index) % 4
            conditions = conditions[offset:] + conditions[:offset]
            if (repeat + index) % 2:
                conditions.reverse()
            for variant, cache in conditions:
                jobs.append(dict(repeat=repeat, matches=matches, complex=complex_schema,
                                 workflow=workflow, variant=variant, cache=cache))
    return jobs


def summarize(trials):
    groups = {}
    for trial in trials:
        job = trial['job']
        group = groups.setdefault(f"{job['variant']}/cache={job['cache']}" + (f"/context={job['context_tokens']}" if job.get("context_tokens") else "") + ("/simple_arguments=True" if job.get("simple_arguments") else ""), [])
        group.append(trial)
    result = {}
    for name, group in groups.items():
        tasks = [e for t in group for e in t['events'] if e.get('kind') == 'task']
        costs = [e.get('cost_usd', 0) for t in group for e in t['events'] if e.get('kind') == 'request']
        successes = sum(bool(e.get('success')) for e in tasks)
        result[name] = dict(sessions=len(group), tasks=len(tasks), successful_tasks=successes,
                            spend_usd=sum(costs), cost_per_success_usd=sum(costs)/successes if successes else None,
                            checkpoints={})
        requests = [e for t in group for e in t['events'] if e.get('kind') == 'request']
        tools = [e for t in group for e in t['events'] if e.get('kind') == 'tool']
        result[name]['describe_calls'] = sum(e.get('name') == 'describe_tool' for e in tools)
        result[name]['search_calls'] = sum(e.get('name') in ('search_tools', 'tool_search') for e in tools)
        result[name]['model_requests'] = len(requests)
        result[name]['admission_seconds'] = sum(e.get('admission_seconds', 0) for e in requests)
        result[name]['cost_statuses'] = {status: sum(e.get('cost_status') == status for e in requests)
            for status in {e.get('cost_status', 'unknown') for e in requests}}
        for field in ('input_tokens', 'output_tokens', 'cached_input_tokens', 'cache_write_tokens'):
            counters = [(e.get('usage') or {}).get(field) for e in requests]
            result[name][field] = dict(known_requests=sum(v is not None for v in counters),
                known_total=sum(v for v in counters if v is not None), unknown_requests=sum(v is None for v in counters))
        result[name]['tasks_by_turn'] = {}
        for turn in range(1, 7):
            rows = [e for e in tasks if e.get('turn') == turn]
            calls = [e for e in requests if e.get('turn') == turn]
            result[name]['tasks_by_turn'][turn] = dict(attempts=len(rows), successes=sum(bool(e.get('success')) for e in rows),
                spend_usd=sum(e.get('cost_usd', 0) for e in calls),
                median_agent_seconds=statistics.median(e.get('agent_elapsed_seconds', e['elapsed_seconds']) for e in rows) if rows else None)
        for checkpoint in (1, 2, 6):
            complete = []
            checkpoint_costs = []
            for t in group:
                selected = [e for e in t['events'] if e.get('kind') == 'task' and e.get('turn', 0) <= checkpoint]
                if len(selected) == checkpoint:
                    complete.append(sum(e.get('agent_elapsed_seconds', e.get('elapsed_seconds', 0)) for e in selected))
                    checkpoint_costs.append(sum(e.get('cost_usd', 0) for e in t['events']
                        if e.get('kind') == 'request' and 1 <= e.get('turn', 0) <= checkpoint))
            result[name]['checkpoints'][checkpoint] = dict(complete_sessions=len(complete), excluded_sessions=len(group)-len(complete),
                mean_cumulative_cost_usd=statistics.mean(checkpoint_costs) if checkpoint_costs else None,
                median_elapsed_seconds=statistics.median(complete) if complete else None)
    return result


def paired_analysis(trials):
    """Paired bootstrap across whole sessions; never resample individual requests."""
    pairs = {}
    for trial in trials:
        j = trial['job']
        key = (j['repeat'], j['matches'], j['complex'], j['workflow'], j['cache'], j.get('context_tokens', 0), j.get('simple_arguments', False))
        pairs.setdefault(key, {})[j['variant']] = trial
    alternatives = {t['job']['variant'] for t in trials} - {'inline'}
    if len(alternatives) > 1:
        raise ValueError('analyze production load and historical describe in separate experiments')
    alternative = next(iter(alternatives), 'describe')
    output = []
    for simple_arguments, context_tokens, cache, matches, complex_schema, workflow, checkpoint in itertools.product(
            sorted({t['job'].get('simple_arguments', False) for t in trials}),
            sorted({t['job'].get('context_tokens', 0) for t in trials}), (True, False), (1, 8), (False, True), ('one', 'independent', 'dependent'), (1, 2, 6)):
        values = {k: [] for k in ('cost_usd', 'elapsed_seconds', 'input_tokens', 'output_tokens',
                                  'cached_input_tokens', 'cache_write_tokens', 'successes', 'model_requests')}
        for key, pair in pairs.items():
            if key[1:] != (matches, complex_schema, workflow, cache, context_tokens, simple_arguments) or set(pair) != {'inline', alternative}:
                continue
            arms = {}
            for arm, trial in pair.items():
                tasks = [e for e in trial['events'] if e.get('kind') == 'task' and 1 <= e.get('turn', 0) <= checkpoint]
                requests = [e for e in trial['events'] if e.get('kind') == 'request' and 1 <= e.get('turn', 0) <= checkpoint]
                if len(tasks) != checkpoint:
                    break
                metrics = dict(cost_usd=sum(e['cost_usd'] for e in requests),
                    elapsed_seconds=sum(e.get('agent_elapsed_seconds', e['elapsed_seconds']) for e in tasks),
                    successes=sum(bool(e.get('success')) for e in tasks), model_requests=len(requests))
                for field in ('input_tokens', 'output_tokens', 'cached_input_tokens', 'cache_write_tokens'):
                    counters = [(e.get('usage') or {}).get(field) for e in requests]
                    metrics[field] = sum(counters) if counters and all(v is not None for v in counters) else None
                arms[arm] = metrics
            if len(arms) != 2:
                continue
            for field in values:
                a, b = arms['inline'][field], arms[alternative][field]
                if a is not None and b is not None:
                    values[field].append(a-b)
        row = dict(alternative=alternative, simple_arguments=simple_arguments, context_tokens=context_tokens, cache=cache, matches=matches, complex=complex_schema, workflow=workflow,
                   checkpoint=checkpoint, eligible_complete_pairs=len(values['cost_usd']),
                   observed_session_pairs=sum(key[1:] == (matches, complex_schema, workflow, cache, context_tokens, simple_arguments) for key in pairs),
                   **{f"differences_inline_minus_{alternative}": {}})
        for field, samples in values.items():
            if not samples:
                continue
            rng = random.Random(42)
            means = sorted(statistics.mean(rng.choices(samples, k=len(samples))) for _ in range(2000))
            row[f'differences_inline_minus_{alternative}'][field] = dict(pairs=len(samples), mean=statistics.mean(samples),
                bootstrap_95_percent=[means[50], means[1949]] if len(samples)>1 else None)
        output.append(row)
    return output


def can_continue(trial):
    events = trial['events']
    if trial['exit_code'] != 0 or any(e.get('cost_status') == 'reserved_unknown' for e in events):
        return False
    results = [e for e in events if e.get('kind') == 'result']
    if not results or results[-1].get('accounting_complete') is False:
        return False
    tasks = [e for e in events if e.get('kind') == 'task']
    return len(tasks) == 6 or (tasks and tasks[-1].get('error') in ('model refused the request', 'model-call limit exhausted'))


def load_contexts(path, model):
    manifest = json.loads(Path(path).read_text())
    if manifest['model'] != model:
        raise ValueError('context calibration model differs from pricing model')
    contexts = {}
    for entry in manifest['contexts']:
        tokens = entry['target_tokens']
        data = (Path(path).parent/entry['filename']).read_bytes()
        if tokens in contexts or hashlib.sha256(data).hexdigest() != entry['sha256']:
            raise ValueError('duplicate context or context hash mismatch')
        data.decode('utf-8')
        contexts[tokens] = dict(entry=entry, data=data)
    if not contexts:
        raise ValueError('empty context sweep')
    return contexts


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--worker', required=True, type=Path)
    parser.add_argument('--output', required=True, type=Path)
    parser.add_argument('--pricing', required=True, type=Path)
    parser.add_argument('--budget-usd', required=True, type=float)
    parser.add_argument('--repeats', type=int, default=5)
    parser.add_argument('--production-load', action='store_true', help='compare inline with production SDK search/load instead of historical describe')
    parser.add_argument('--quick', action='store_true', help='only eight-match complex dependent workflow')
    parser.add_argument('--context-manifest', type=Path, help='calibrated shared reference files for size sweep')
    parser.add_argument('--cache-only', action='store_true', help='cache-enabled conditions only')
    parser.add_argument('--simple-arguments', action='store_true', help='separate control: retain large schemas but optional nested options')
    parser.add_argument('--seed', type=int, default=20261115)
    parser.add_argument('--live', action='store_true', help='explicitly authorize paid inference within budget')
    parser.add_argument('--dry-run', action='store_true')
    parser.add_argument('--resume', action='store_true', help='continue unattempted scheduled sessions only')
    args = parser.parse_args()
    prices = load_pricing(args.pricing)
    if args.repeats < 1 or not math.isfinite(args.budget_usd) or args.budget_usd <= 0:
        parser.error('positive repeats and finite positive budget required')
    jobs = schedule(args.repeats, args.seed)
    if args.quick:
        jobs = [j for j in jobs if j['matches'] == 8 and j['complex'] and j['workflow'] == 'dependent']
    if args.cache_only:
        jobs = [j for j in jobs if j['cache']]
    if args.simple_arguments:
        jobs = [dict(j, simple_arguments=True) for j in jobs]
    if args.production_load:
        jobs = [dict(j, variant='load') if j['variant']=='describe' else j for j in jobs]
    contexts = load_contexts(args.context_manifest, prices['model']) if args.context_manifest else {}
    if contexts:
        sizes = sorted(contexts)
        random.Random(args.seed).shuffle(sizes)
        jobs = [dict(job, context_tokens=size) for size in sizes for job in jobs]
    if args.dry_run:
        print(json.dumps(dict(sessions=len(jobs), tasks=len(jobs)*6, budget_usd=args.budget_usd, jobs=jobs), indent=2))
        return
    if not args.live:
        parser.error('live execution requires --live and an explicitly authorized budget')
    worker = args.worker.resolve(strict=True)
    frozen_pricing = args.output/'pricing.json'
    binary_hash = hashlib.sha256(worker.read_bytes()).hexdigest()
    trials, spent = [], 0.0
    if args.resume:
        manifest = json.loads((args.output/'manifest.json').read_text())
        trials = json.loads((args.output/'results.json').read_text())
        if (manifest['jobs'] != jobs or manifest['pricing'] != prices or manifest['worker_sha256'] != binary_hash
                or manifest['budget_usd'] != args.budget_usd or load_pricing(frozen_pricing) != prices
                or manifest.get('transport_environment', '') != os.environ.get('GODEBUG', '')
                or manifest.get('contexts', {}) != {str(k):v['entry'] for k,v in contexts.items()}):
            parser.error('resume requires unchanged schedule, pricing, binary, and total budget')
        for tokens, context in contexts.items():
            if (args.output/'contexts'/f'{tokens}.txt').read_bytes() != context['data']:
                parser.error('frozen context changed')
        if not trials or not can_continue(trials[-1]):
            parser.error('cannot resume uncertain accounting or infrastructure failure')
        spent = sum(e['cost_usd'] for t in trials for e in t['events'] if e.get('kind') == 'request')
    else:
        args.output.mkdir(parents=True, exist_ok=False)
        frozen_pricing.write_text(json.dumps(prices, indent=2))
        if contexts:
            (args.output/'contexts').mkdir()
            for tokens, context in contexts.items():
                (args.output/'contexts'/f'{tokens}.txt').write_bytes(context['data'])
        manifest = dict(pricing=prices, jobs=jobs, contexts={str(k):v['entry'] for k,v in contexts.items()}, seed=args.seed, budget_usd=args.budget_usd,
                        worker_sha256=binary_hash, transport_environment=os.environ.get('GODEBUG', ''),
                        revision=subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip(),
                        dirty=subprocess.check_output(['git', 'status', '--porcelain'], text=True))
        (args.output/'manifest.json').write_text(json.dumps(manifest, indent=2))
    for index, job in enumerate(jobs):
        if index < len(trials):
            continue
        if spent >= args.budget_usd:
            break
        namespace = uuid.uuid4().hex
        command = [str(worker), '--matches', str(job['matches']), '--complex='+str(job['complex']).lower(),
                   '--workflow', job['workflow'], '--variant', job['variant'], '--cache='+str(job['cache']).lower(),
                   '--model', prices['model'], '--namespace', namespace,
                   '--pricing', str(frozen_pricing.resolve()), '--budget-usd', str(args.budget_usd-spent)]
        if job.get('context_tokens'):
            command += ['--context-file', str((args.output/'contexts'/f"{job['context_tokens']}.txt").resolve())]
        if job.get('simple_arguments'):
            command += ['--simple-arguments']
        trial_dir = args.output/f'{index:04d}'
        trial_dir.mkdir()
        events = []
        pending = 0.0
        failure = None
        with (trial_dir/'events.jsonl').open('w') as log, (trial_dir/'stderr.log').open('w') as stderr:
            process = subprocess.Popen(command, stdout=subprocess.PIPE, stderr=stderr, text=True,
                env=dict(os.environ, ZENLOOP_LIVE_TESTS='1'))
            watchdog = threading.Timer(780, process.kill)
            watchdog.start()
            try:
                for line in process.stdout:
                    log.write(line)
                    log.flush()
                    event = json.loads(line)
                    events.append(event)
                    if event.get('kind') == 'admission':
                        pending = event['reserved_usd']
                    if event.get('kind') == 'request':
                        cost = event.get('cost_usd')
                        if isinstance(cost, bool) or not isinstance(cost, (int, float)) or not math.isfinite(cost) or cost < 0:
                            events.pop()  # Raw malformed record remains in the evidence log.
                            raise ValueError('missing or invalid request cost; stopping')
                        spent += cost
                        pending = 0.0
                status = process.wait(timeout=5)
            except BaseException as error:
                process.kill()
                process.wait()
                failure = error
                status = -1
            finally:
                watchdog.cancel()
        if pending:
            spent += pending
            unknown = dict(kind='request', source='controller_pending_reservation', cost_usd=pending,
                           cost_status='reserved_unknown', usage=None, error='worker stopped with in-flight reservation')
            events.append(unknown)
            with (trial_dir/'events.jsonl').open('a') as log:
                log.write(json.dumps(unknown)+'\n')
        trials.append(dict(job=job, namespace=namespace, exit_code=status, events=events))
        (args.output/'results.json').write_text(json.dumps(trials, indent=2))
        (args.output/'summary.json').write_text(json.dumps(dict(spent_usd=spent, attempted_sessions=len(trials),
            completed_sessions=sum(sum(e.get('kind') == 'task' for e in t['events']) == 6 for t in trials),
            planned_sessions=len(jobs), groups=summarize(trials), paired=paired_analysis(trials)), indent=2))
        if failure is not None:
            raise failure
        # Stop on incomplete/unknown accounting; never replace a failed session.
        if not can_continue(trials[-1]):
            break


if __name__ == '__main__':
    main()
