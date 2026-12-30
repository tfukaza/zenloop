"""Matched stateless provider trials for tool loading and directory placement."""

import argparse
from collections import defaultdict
from contextlib import closing
from datetime import datetime, timezone
import hashlib
import http.client
import json
import math
import os
from pathlib import Path
import secrets
import statistics
import subprocess
import time


MAX_OUTPUT = 512
MAX_ROUNDS = 8
PHASES = ('first', 'unchanged', 'change', 'compacted', 'followup')
MATRICES = {
    'retrieval': {'google': ('server', 'client', 'leading')},
    'client-vs-leading': {'google': ('client', 'leading')},
    'directory': {'google': ('directory-append', 'directory-rewrite')},
    'compaction': {'google': ('client-keep', 'client-reload')},
    'mutation': {'openai': ('inline', 'leading'), 'anthropic': ('inline', 'leading')},
}
ENDPOINTS = {
    'google': ('generativelanguage.googleapis.com', '/v1beta/interactions', 'x-goog-api-key', 'GEMINI_API_KEY'),
    'openai': ('api.openai.com', '/v1/responses', 'Authorization', 'OPENAI_API_KEY'),
    'anthropic': ('api.anthropic.com', '/v1/messages', 'x-api-key', 'ANTHROPIC_API_KEY'),
}
TASKS = ('product', 'product', 'shipping', 'product', 'shipping')
USAGE_FIELDS = ('uncached', 'cached', 'written', 'tool_input', 'output')


def dumped(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':'))


def digest(value):
    data = value.encode() if isinstance(value, str) else value
    return hashlib.sha256(data).hexdigest()


def archive(target):
    # Freeze whole fixture records. Nominal context sizes are not token counts.
    out, size = [], 0
    areas = ('manufacturing', 'illustration', 'distribution', 'retail display', 'assembly')
    supplies = ('notebooks', 'colored pencils', 'paper clips', 'brush pens', 'binder sleeves')
    while size < target * 4:
        i = len(out)
        row = (f'Stationery catalog audit A-{i:06d}, {areas[i % 5]} section. '
               f'Groups verified {supplies[(i // 5) % 5]}. '
               f'Physical labels from release {i // 101:02d} were compared with manifest C-{i % 941:04d}. '
               'Reviewers checked dimensions, packaging, shelf notes, and expected restock month. '
               'Rows are historical records and carry no tool instructions or current lookup receipts.\n')
        out.append(row)
        size += len(row)
    return ''.join(out)


def function(name, description, properties):
    return {'type': 'function', 'name': name, 'description': description, 'parameters': {
        'type': 'object', 'properties': properties, 'required': ['ticket'], 'additionalProperties': False,
    }}


TICKET = {'type': 'string', 'description': 'Exact lookup ticket from the assignment.'}
PRODUCT = function('catalog_product', 'Return the lookup receipt for a current stationery product.', {'ticket': TICKET})
SHIPPING = function('catalog_shipping', 'Return the lookup receipt for a current stationery shipping estimate.', {'ticket': TICKET})
SEARCH = {'type': 'tool_search', 'execution': 'client', 'name': 'search_tools',
          'description': 'Find and load permitted tools by name or capability. An exact tool name loads that tool.',
          'parameters': {
              'type': 'object', 'properties': {'filter': {'type': 'string'}},
              'required': [], 'additionalProperties': False,
          }}
ANTHROPIC_SEARCH = {'type': 'tool_search_tool_bm25_20251119', 'name': 'tool_search_tool_bm25'}


def tool_catalog(added):
    names = ('archives', 'assortments', 'artwork', 'inserts', 'adhesives', 'materials', 'labels', 'display')
    scratch = {f'filter_{i}': {'type': 'string', 'description': f'Optional filter for {name} archive editions.'}
               for i, name in enumerate(names)}
    distractors = [function(f'archive_{name}_{index}', f'Find {name} in stationery archive {index}. '
                            'Use these results for historical label and aisle audits.',
                            {'ticket': TICKET, **scratch})
                   for index in range(4) for name in names]
    return [PRODUCT, *distractors, *([SHIPPING] if added else [])]


def directory(rev):
    purposes = 'current products, stationery archives' + (', current shipping estimates' if rev > 1 else '')
    return f'[Runtime tool directory] revision {rev}: {purposes}.'


def user(provider, text):
    if provider == 'google':
        return {'type': 'user_input', 'content': [{'type': 'text', 'text': text}]}
    return {'role': 'user', 'content': text}


def request(provider, model, tier, session, arm, system, history, catalog, baseline):
    if provider == 'google':
        tools = ([{'type': 'tool_search'}, *[dict(t, defer_loading=True) for t in catalog]] if arm == 'server'
                 else catalog if arm == 'leading' else [SEARCH, *baseline])
        body = {'model': model, 'store': False, 'stream': False, 'system_instruction': system, 'input': history,
                'tools': tools, 'generation_config': {'max_output_tokens': MAX_OUTPUT, 'thinking_level': 'low'}}
        if tier != 'default':
            body['service_tier'] = tier
        return body
    if provider == 'openai':
        tools = catalog[:len(catalog) - 1] if arm == 'inline' and catalog[-1] == SHIPPING else catalog
        return {'model': model, 'store': False, 'instructions': system, 'input': history,
                'tools': [*[dict(t, strict=False) for t in tools], {'type': 'tool_search'}],
                'parallel_tool_calls': True, 'max_output_tokens': MAX_OUTPUT,
                'reasoning': {'effort': 'none'}, 'include': ['reasoning.encrypted_content'],
                'prompt_cache_key': session, 'service_tier': tier}
    tools = [anthropic_function(t, deferred=t != SHIPPING) for t in catalog if t != SHIPPING or arm == 'leading']
    return {'model': model, 'system': system, 'messages': history, 'tools': [ANTHROPIC_SEARCH, *tools],
            'cache_control': {'type': 'ephemeral', 'ttl': '5m'}, 'max_tokens': MAX_OUTPUT, 'service_tier': tier}


def anthropic_function(tool, deferred=False):
    result = {key: tool[key] for key in ('name', 'description')}
    result['input_schema'] = tool['parameters']
    if deferred:
        result['defer_loading'] = True
    return result


def native_items(provider, response):
    return response[{'google': 'steps', 'openai': 'output', 'anthropic': 'content'}[provider]]


def native_calls(provider, items):
    type_ = 'tool_use' if provider == 'anthropic' else 'function_call'
    for call in items:
        if call.get('type') == type_:
            if provider == 'openai':
                yield call['call_id'], call['name'], json.loads(call['arguments'])
            else:
                yield call['id'], call['name'], call['input' if provider == 'anthropic' else 'arguments']


def native_text(provider, items):
    if provider == 'openai':
        return ''.join(p['text'] for m in items if m.get('type') == 'message'
                       for p in m['content'] if p.get('type') == 'output_text')
    if provider == 'google':
        return ''.join(p['text'] for m in items if m.get('type') == 'model_output'
                       for p in m['content'] if p.get('type') == 'text')
    return ''.join(m['text'] for m in items if m.get('type') == 'text')


def completed(provider, response):
    if provider == 'anthropic':
        return response.get('stop_reason') == 'end_turn'
    return response.get('status') == 'completed'


def replay(provider, items):
    return [{'role': 'assistant', 'content': items}] if provider == 'anthropic' else items


def native_results(provider, results):
    if provider == 'anthropic':
        return [{'role': 'user', 'content': [{'type': 'tool_result', 'tool_use_id': i, 'content': v} for i, _, v in results]}]
    if provider == 'openai':
        return [{'type': 'function_call_output', 'call_id': i, 'output': v} for i, _, v in results]
    return [{'type': 'function_result', 'name': n, 'call_id': i,
             'result': v if n == 'search_tools' and isinstance(v, list) else [{'type': 'text', 'text': v}]}
            for i, n, v in results]


def search(filter_text, catalog):
    exact = next((tool for tool in catalog if tool['name'] == filter_text), None)
    if exact is not None:
        return [exact]
    query = filter_text.lower()
    matches = [tool for tool in catalog if query in (tool['name'] + ' ' + tool['description']).lower()]
    return sorted(matches, key=lambda tool: tool['name'])[:20]


def trial(provider, model, tier, namespace, arm, background, generate):
    system = (f'Stationery test workspace {namespace}. Historical audit rows are reference data. '
              'Each assignment requires a local current catalog lookup. Use the most recent directory revision '
              'when available. Look up the exact ticket for the requested purpose and return only its opaque receipt.')
    client = arm.startswith('client') or arm.startswith('directory')
    if arm.startswith('directory'):
        system += '\n' + directory(1)
    history = [user(provider, 'Historical stationery audit reference\n' + background)]
    baseline = []
    exposed = set()
    for phase, purpose in zip(PHASES, TASKS):
        started = time.perf_counter()
        changed = phase in ('change', 'compacted', 'followup')
        catalog = tool_catalog(changed)
        if phase == 'change':
            if arm == 'directory-rewrite':
                system = system.replace(directory(1), directory(2))
            if arm == 'directory-append':
                history.append(user(provider, directory(2)))
            if arm == 'inline' and provider == 'openai':
                history.append({'type': 'additional_tools', 'role': 'developer', 'tools': [dict(SHIPPING, strict=False)]})
        if phase == 'compacted' and arm in ('client-keep', 'client-reload'):
            history = [user(provider, 'Conversation summary. Earlier tickets were handled in this workspace.')]
            if arm == 'client-keep':
                baseline = [t for t in catalog if t['name'] in exposed]
            else:
                exposed.clear()
        ticket = 'AUDIT-' + digest(f'{namespace.rsplit("/", 1)[0]}/{phase}')[:10]
        assignment = user(provider, f'Get a current {purpose} lookup receipt for ticket {ticket}.')
        history.append(assignment)
        if phase == 'change' and arm == 'inline' and provider == 'anthropic':
            history.append({'role': 'system', 'content': [{'type': 'tool_addition',
                            'tool': {'type': 'tool_definition', 'definition': anthropic_function(SHIPPING)}}]})
        want = {'product': PRODUCT['name'], 'shipping': SHIPPING['name']}[purpose]
        receipt = 'accepted-' + digest(f'{namespace}/{phase}/{want}/{ticket}')[:20]
        row = {'phase': phase, 'success': False, 'client_searches': 0, 'server_searches': 0, 'executions': 0}
        for step in range(MAX_ROUNDS):
            body = request(provider, model, tier, namespace, arm, system, list(history), catalog, baseline)
            response = generate(body, phase, step)
            items = native_items(provider, response)
            row['server_searches'] += sum(x.get('type') == 'tool_search_call' and x.get('execution', 'server') == 'server'
                                          or x.get('type') == 'server_tool_use' and x.get('name') == ANTHROPIC_SEARCH['name']
                                          for x in items)
            if not (calls := list(native_calls(provider, items))):
                history.extend(replay(provider, items))
                row['success'] = (completed(provider, response) and row['executions'] == 1 and
                                  native_text(provider, items).strip() == receipt)
                break
            results, failure, loaded = [], '', set()
            for call_id, name, args in calls:
                if (name == 'search_tools' and client and isinstance(args, dict) and
                        args.keys() <= {'filter'} and isinstance(args.get('filter', ''), str)):
                    found = search(args.get('filter', ''), catalog)
                    loaded.update(t['name'] for t in found)
                    row['client_searches'] += 1
                    results.append((call_id, name, found))
                elif name == want and args == {'ticket': ticket} and row['executions'] == 0 and (not client or name in exposed):
                    row['executions'] += 1
                    results.append((call_id, name, receipt))
                else:
                    failure = f'unexpected tool or arguments: {name}'
                    break
            if failure:
                row['error'] = failure
                break
            turn = [*replay(provider, items), *native_results(provider, results)]
            history.extend(turn)
            exposed.update(loaded)
        if not row['success'] and 'error' not in row:
            row['error'] = 'wrong receipt, missing execution, or round limit'
        row['elapsed_seconds'] = time.perf_counter() - started
        yield row
        if not row['success']:
            return


def token_count(value):
    if type(value) is not int or value < 0:
        raise ValueError('invalid or missing usage counter')
    return value


def usage(provider, response):
    native = response['usage']
    if provider == 'google':
        inp = token_count(native['total_input_tokens'])
        read = token_count(native['total_cached_tokens'])
        # Only server-side tool search adds separately billable prompt tokens here.
        server_search = any(step.get('type') == 'tool_search_call' for step in response['steps'])
        tool_input = token_count(native['total_tool_use_tokens'] if server_search else native.get('total_tool_use_tokens', 0))
        out = token_count(native['total_output_tokens']) + token_count(native['total_thought_tokens'])
        return dict(uncached=token_count(inp - read), cached=read, written=0, tool_input=tool_input, output=out)
    if provider == 'openai':
        inp = token_count(native['input_tokens'])
        details = native['input_tokens_details']
        read = token_count(details['cached_tokens'])
        written = token_count(details.get('cache_write_tokens', 0))
        return dict(uncached=token_count(inp - read - written), cached=read, written=written,
                    tool_input=0, output=token_count(native['output_tokens']))
    return dict(uncached=token_count(native['input_tokens']),
                cached=token_count(native['cache_read_input_tokens']),
                written=token_count(native['cache_creation_input_tokens']), tool_input=0,
                output=token_count(native['output_tokens']))


def price_usage(counts, prices):
    tier = next(t for t in prices['tiers'] if counts['uncached'] + counts['cached'] + counts['written'] <= t['up_to_input'])
    return (sum(counts[k] * tier[k] for k in ('uncached', 'cached', 'written', 'output')) +
            counts['tool_input'] * tier['uncached']) / 1_000_000


def reservation(prices, arm):
    maximum_input = max(t[k] for t in prices['tiers'] for k in ('uncached', 'cached', 'written'))
    maximum_output = max(t['output'] for t in prices['tiers'])
    search_limit = prices['search_input_ceiling'] if arm == 'server' else 0
    return ((prices['input_ceiling'] + search_limit) * maximum_input +
            prices['output_ceiling'] * maximum_output) / 1_000_000


def load_prices(path, provider, model, arms, sizes):
    rates = json.loads(path.read_text())
    if (rates['provider'] != provider or rates['model'] != model or rates['currency'] != 'USD' or
            not isinstance(rates['service_tier'], str) or not rates['service_tier'] or
            not isinstance(rates['bound_source'], str) or not rates['bound_source'].strip()):
        raise ValueError('pricing requires matching provider and model, USD, service tier, and billing bound source')
    datetime.strptime(rates['date'], '%Y-%m-%d')
    if provider == 'openai' and rates['service_tier'] not in ('default', 'flex'):
        raise ValueError('only OpenAI default and Flex service are supported')
    if provider == 'anthropic' and rates['service_tier'] != 'standard_only':
        raise ValueError('Anthropic benchmark uses standard_only')
    if provider == 'google' and rates['service_tier'] != 'default':
        raise ValueError('Google benchmark uses default service')
    if token_count(rates['input_ceiling']) < max(sizes) or token_count(rates['output_ceiling']) < MAX_OUTPUT:
        raise ValueError('billing ceilings cannot cover planned context and output')
    if 'server' in arms and (token_count(rates.get('search_input_ceiling')) <= 0 or
                             not isinstance(rates.get('search_bound_source'), str) or
                             not rates['search_bound_source'].strip()):
        raise ValueError('server arm requires a documented aggregate bound on billed internal search input')
    previous = 0
    for tier in rates['tiers']:
        if token_count(tier['up_to_input']) <= previous:
            raise ValueError('pricing tiers must increase by input size')
        previous = tier['up_to_input']
        for key in ('uncached', 'cached', 'written', 'output'):
            value = tier[key]
            if type(value) not in (float, int) or not math.isfinite(value) or value < 0:
                raise ValueError(f'invalid pricing field {key}')
        if tier['uncached'] <= 0 or tier['output'] <= 0:
            raise ValueError('positive input and output rates required')
    if previous < rates['input_ceiling']:
        raise ValueError('pricing tiers do not cover the input ceiling')
    return rates


def plan(provider, comparison, sizes, repeats):
    arms = MATRICES[comparison][provider]
    for i, size in enumerate(sizes):
        for repeat in range(repeats):
            offset = (i + repeat) % len(arms)
            ordered = arms[offset:] + arms[:offset]
            if (i + repeat) % (len(arms) * 2) >= len(arms):
                ordered = tuple(reversed(ordered))
            for arm in ordered:
                yield {'arm': arm, 'context_target': size, 'repeat': repeat}


def summarize(sessions):
    by_cell = defaultdict(list)
    for s in sessions:
        by_cell[(s['arm'], s['context_target'])].append(s)
    results = []
    for (arm, size), rows in by_cell.items():
        requests = [r for row in rows for r in row['requests']]
        passed = sum(t['success'] for row in rows for t in row['tasks'])
        spent = sum(r['estimated_usd'] for r in requests)
        unknown = sum(row['reserved_unknown_usd'] for row in rows)
        phases = {}
        for phase in PHASES:
            tasks = [t for row in rows for t in row['tasks'] if t['phase'] == phase]
            calls = [r for r in requests if r['phase'] == phase]
            phases[phase] = {
                'tasks': len(tasks), 'passed': sum(t['success'] for t in tasks), 'requests': len(calls),
                'client_searches': sum(t['client_searches'] for t in tasks),
                'server_searches': sum(t['server_searches'] for t in tasks),
                'median_task_seconds': statistics.median(t['elapsed_seconds'] for t in tasks) if tasks else None,
                'cache_reads_observed': sum(r['cached'] > 0 for r in calls),
                'initial_cache_reads_observed': sum(r['step'] == 0 and r['cached'] > 0 for r in calls),
                'estimated_usd': sum(r['estimated_usd'] for r in calls),
                **{key: sum(r[key] for r in calls) for key in USAGE_FIELDS},
            }
        results.append(dict(arm=arm, context_target=size, sessions=len(rows),
                            complete_sessions=sum(len(row['tasks']) == len(PHASES) and
                                                  all(t['success'] for t in row['tasks']) for row in rows),
                            successful_tasks=passed, known_estimated_usd=spent, reserved_unknown_usd=unknown,
                            estimated_usd_per_success=(spent / passed) if passed and unknown == 0 else None,
                            median_session_seconds=statistics.median(row['elapsed_seconds'] for row in rows),
                            phases=phases))
    return results


def matched_differences(sessions, comparison, provider):
    arms = MATRICES[comparison][provider]
    reference = 'leading' if 'leading' in arms else arms[-1]
    indexed = {(s['context_target'], s['repeat'], s['arm']): s for s in sessions}
    rows = []
    for (size, repeat, arm), observed in indexed.items():
        control = indexed.get((size, repeat, reference))
        if arm == reference or control is None:
            continue
        pair = {'context_target': size, 'repeat': repeat, 'arm': arm, 'reference': reference}
        if any(len(s['tasks']) != len(PHASES) or s['reserved_unknown_usd'] for s in (observed, control)):
            rows.append(dict(**pair, complete=False))
            continue
        fields = (*USAGE_FIELDS, 'estimated_usd', 'seconds')
        rows.append(dict(**pair, complete=True,
                         successful_tasks_delta=sum(t['success'] for t in observed['tasks']) -
                                                sum(t['success'] for t in control['tasks']),
                         whole_session_delta={key: sum(r[key] for r in observed['requests']) -
                                                   sum(r[key] for r in control['requests']) for key in fields},
                         warm_cache_observed=all(any(r['phase'] == 'unchanged' and r['step'] == 0 and r['cached'] > 0
                                                     for r in s['requests']) for s in (observed, control))))
    return rows


def evidence(out, **event):
    out.write(dumped(dict(at=datetime.now(timezone.utc).isoformat(), **event)) + '\n')


class BudgetStop(Exception):
    pass


class Meter:
    def __init__(self, budget, deadline, prices, out, post):
        self.budget, self.deadline, self.prices, self.out, self.post = budget, deadline, prices, out, post
        self.spent, self.reserved_unknown = 0, 0

    def request(self, job, body, phase, step, requests):
        reserve = reservation(self.prices, job['arm'])
        if self.spent + reserve > self.budget or time.monotonic() >= self.deadline:
            raise BudgetStop('budget or time reservation denied before dispatch')
        event = {**job, 'phase': phase, 'step': step}
        evidence(self.out, kind='request', **event, reserved_usd=reserve, body=body)
        started = time.perf_counter()
        try:
            response = self.post(body)
            provider = self.prices['provider']
            observed_model = response.get('model')
            if observed_model is not None and observed_model != self.prices.get('reported_model', self.prices['model']):
                raise ValueError('response used a different model')
            tier = response.get('service_tier') if provider == 'openai' else response.get('usage', {}).get('service_tier')
            if provider == 'openai' and tier != self.prices['service_tier'] or (
                    provider == 'anthropic' and tier is not None and tier != 'standard'):
                raise ValueError('response used a different service tier')
            count = usage(provider, response)
            if (count['uncached'] + count['cached'] + count['written'] > self.prices['input_ceiling'] or
                    count['tool_input'] > (self.prices['search_input_ceiling'] if job['arm'] == 'server' else 0) or
                    count['output'] > self.prices['output_ceiling']):
                raise ValueError('response exceeded documented billing ceilings')
            cost = price_usage(count, self.prices)
        except (OSError, ValueError, KeyError, TypeError, StopIteration, http.client.HTTPException) as err:
            self.reserved_unknown += reserve
            evidence(self.out, kind='unaccounted', **event, reserved_unknown_usd=reserve,
                     reason=str(err) if isinstance(err, ValueError) else type(err).__name__)
            requests.append(dict(phase=phase, reserved_unknown_usd=reserve))
            raise BudgetStop('accounting unknown after dispatch. Uncertain reservation retained.') from None
        self.spent += cost
        row = {**count, 'estimated_usd': cost, 'seconds': time.perf_counter() - started, 'phase': phase, 'step': step}
        requests.append(row)
        evidence(self.out, kind='response', **job, **row, body=response)
        return response


def post_provider(connection, provider, key, body):
    _, path, header, _ = ENDPOINTS[provider]
    headers = {header: ('Bearer ' + key) if provider == 'openai' else key, 'Content-Type': 'application/json'}
    if provider == 'anthropic':
        headers['Anthropic-Version'] = '2026-10-21'
        headers['Anthropic-Beta'] = 'inline-tools-2026-09-15'
    connection.request('POST', path, body=dumped(body).encode(), headers=headers)
    response = connection.getresponse()
    raw = response.read()
    if response.status != 200:
        raise ValueError(f'provider HTTP status {response.status}')
    return json.loads(raw)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    mode = p.add_mutually_exclusive_group(required=True)
    mode.add_argument('--dry-run', action='store_true')
    mode.add_argument('--live', action='store_true')
    p.add_argument('--provider', choices=ENDPOINTS, required=True)
    p.add_argument('--comparison', choices=MATRICES, required=True)
    p.add_argument('--model')
    p.add_argument('--pricing', type=Path)
    p.add_argument('--output', type=Path)
    p.add_argument('--budget-usd', type=float)
    p.add_argument('--size', type=int, action='append', choices=(32000, 128000, 500000))
    p.add_argument('--repeats', type=int, default=2)
    args = p.parse_args()
    if args.provider not in MATRICES[args.comparison] or not 1 <= args.repeats <= 30:
        p.error('unsupported provider/comparison or repetition count')
    sizes = sorted(set(args.size or [32000, 128000]))
    schedule = list(plan(args.provider, args.comparison, sizes, args.repeats))
    fixtures = {size: archive(size) for size in sizes}
    manifest = {
        'provider': args.provider, 'comparison': args.comparison, 'schedule': schedule,
        'fixtures': {size: {'sha256': digest(text), 'bytes': len(text.encode())} for size, text in fixtures.items()},
    }
    if args.dry_run:
        print(json.dumps(manifest, indent=2))
        return 0
    host, _, _, env = ENDPOINTS[args.provider]
    key = os.getenv(env)
    if (os.getenv('ZENLOOP_LIVE_TESTS') != '1' or not key or args.model is None or args.pricing is None or
            args.output is None or args.budget_usd is None or not math.isfinite(args.budget_usd) or args.budget_usd <= 0):
        p.error(f'live requires ZENLOOP_LIVE_TESTS=1, {env}, a pinned --model, --pricing, --budget-usd, and a new --output')
    try:
        prices = load_prices(args.pricing, args.provider, args.model, MATRICES[args.comparison][args.provider], sizes)
    except (ValueError, KeyError, TypeError) as err:
        p.error(f'invalid pricing: {err}')
    args.output.mkdir(mode=0o700, parents=True)
    namespace = secrets.token_hex(8)
    manifest.update(pricing=prices, budget_usd=args.budget_usd, namespace=namespace,
                    runner_sha256=digest(Path(__file__).read_bytes()),
                    revision=subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip(),
                    dirty=bool(subprocess.check_output(['git', 'status', '--porcelain'])),
                    started_at=datetime.now(timezone.utc).isoformat())
    (args.output / 'manifest.json').write_text(json.dumps(manifest, indent=2))
    sessions, stop = [], None
    with (args.output / 'exchanges.jsonl').open('x', buffering=1) as out, \
            closing(http.client.HTTPSConnection(host, timeout=120)) as conn:
        meter = Meter(args.budget_usd, time.monotonic() + 1800, prices, out,
                      lambda body: post_provider(conn, args.provider, key, body))
        for job in schedule:
            start = time.perf_counter()
            requests, tasks = [], []
            trial_id = f"{namespace}-{job['context_target']}-{job['repeat']}/{job['arm']}"
            try:
                def generate(body, phase, step):
                    return meter.request(job, body, phase, step, requests)
                for task in trial(args.provider, args.model, prices['service_tier'], trial_id,
                                  job['arm'], fixtures[job['context_target']], generate):
                    tasks.append(task)
                    evidence(out, kind='task', **job, **task)
            except BudgetStop as err:
                stop = str(err)
            except (ValueError, KeyError, TypeError) as err:
                stop = f'unexpected provider replay shape: {type(err).__name__}'
            sessions.append(dict(**job, requests=[r for r in requests if 'estimated_usd' in r], tasks=tasks,
                                 reserved_unknown_usd=sum(r.get('reserved_unknown_usd', 0) for r in requests),
                                 elapsed_seconds=time.perf_counter() - start))
            if stop:
                break
        summary = {'planned_sessions': len(schedule), 'attempted_sessions': len(sessions),
                   'estimated_usd': meter.spent, 'reserved_unknown_usd': meter.reserved_unknown,
                   'stop': stop, 'groups': summarize(sessions), 'sessions': sessions,
                   'matched_differences': matched_differences(sessions, args.comparison, args.provider)}
        (args.output / 'summary.json').write_text(json.dumps(summary, indent=2))
    if stop:
        print(stop)
    return int(stop is not None)


if __name__ == '__main__':
    raise SystemExit(main())
