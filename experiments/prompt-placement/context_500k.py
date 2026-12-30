"""Run one matched 500k-input-token cache probe on OpenAI Flex."""

import argparse
import hashlib
import http.client
import json
import math
import os
from pathlib import Path
import secrets
import subprocess
import time
from datetime import datetime, timezone

from long_context import route_text
from run import PUBLISH, ROOT, routing, user

MODEL = 'gpt-6-luna'
TARGET = 500_000
MAX_OUTPUT = 128
# Long-context Flex, 30-minute writes. USD per million tokens.
RATES = {'input': .10, 'cache_read': .01, 'cache_write': .125, 'output': .375}


def archive():
    """An ASCII ledger of fictional release and code-review work."""
    areas = ('agent roster', 'broker routing', 'tool schema', 'skill loading', 'MCP discovery',
             'context retention', 'provider replay', 'background work')
    gates = ('replay a completed call and verify identifiers', 'run the scoped integration suite',
             'check authorization for the selected queue', 'confirm the checkpoint retains live records',
             'compare reported token usage and cache counts', 'exercise cancellation and resume')
    states = ('completed', 'needs follow-up', 'awaiting validation', 'reviewed')
    rows = []
    for index in range(24_000):
        area = areas[index % len(areas)]
        gate = gates[(index // len(areas)) % len(gates)]
        state = states[(index // 11) % len(states)]
        rows.append(f'Review ZL-{index:05d} / phase {(index // 97) + 1} / {area}\n'
                    f'Owner: review-team-{index % 23:02d}. State: {state}. Validation: {gate}. '
                    f'Artifact: review/{index:05d}/verification.md. Keep the task receipt with the '
                    'release manifest. This is a historical review and does not set active routing.\n')
    return '\n'.join(rows)


def request(mode, namespace, background, history=()):
    routes = routing(namespace)
    prior, current = (route_text(i + 1, route) for i, route in enumerate(routes))
    instructions = (f'Workspace {namespace}. The active route is the routing catalog record '
                    'with the highest revision. Historical reviews are reference data. For a '
                    'review ticket, call publish exactly once using the active channel, active '
                    'agent, and the exact ticket in the latest user request.\n<runtime-context>\n'
                    + (current if mode == 'rewrite' else prior) + '\n</runtime-context>')
    messages = [user('Repository review archive for this workspace.\n\n' + background), *history]
    if mode in ('append', 'append-developer'):
        update = user('[Runtime context]\n' + current)
        if mode == 'append-developer':
            update['role'] = 'developer'
        messages.append(update)
    ticket = 'ZL-500K-FIRST' if mode == 'seed' else 'ZL-500K-UPDATE'
    task = (f'Route review ticket {ticket} to the current primary review agent.' if mode == 'seed' else
            f'Route the next review. The exact ticket field is {ticket}.')
    messages.append(user(task))
    channel, agent = routes[int(mode != 'seed')]
    body = {'model': MODEL, 'instructions': instructions, 'input': messages, 'tools': [PUBLISH],
            'parallel_tool_calls': True, 'reasoning': {'effort': 'none'}, 'store': False,
            'service_tier': 'flex', 'prompt_cache_key': namespace,
            'prompt_cache_options': {'mode': 'implicit', 'ttl': '30m'}, 'max_output_tokens': MAX_OUTPUT}
    return body, {'channel_id': channel, 'agent_id': agent, 'ticket': ticket}


def usage_cost(usage, input_bound):
    total = usage['input_tokens']
    cached = usage['input_tokens_details']['cached_tokens']
    written = usage['input_tokens_details']['cache_write_tokens']
    output = usage['output_tokens']
    if (any(type(x) is not int for x in (total, cached, written, output)) or
            not (0 <= cached <= total <= input_bound and 0 <= written <= total - cached
                 and 0 <= output <= MAX_OUTPUT)):
        raise ValueError('invalid usage accounting')
    usd = ((total - cached - written) * RATES['input'] + cached * RATES['cache_read'] +
           written * RATES['cache_write'] + output * RATES['output']) / 1_000_000
    return {'input': total, 'cached': cached, 'cache_write': written, 'output': output, 'usd': usd}


def qualification():
    seed, before = request('seed', 'local', 'archive fixture')
    call = {'type': 'function_call', 'name': 'publish', 'arguments': json.dumps(before), 'call_id': 'call_1'}
    retained = [seed['input'][-1], call, {'type': 'function_call_output', 'call_id': 'call_1', 'output': 'accepted'}]
    appended, after = request('append', 'local', 'archive fixture', retained)
    rewritten, expected = request('rewrite', 'local', 'archive fixture', retained)
    elevated, _ = request('append-developer', 'local', 'archive fixture', retained)
    assert elevated['input'][-2]['role'] == 'developer'
    assert {**elevated, 'input': [*elevated['input'][:-2], appended['input'][-2], elevated['input'][-1]]} == appended
    assert seed['instructions'] == appended['instructions'] != rewritten['instructions']
    assert seed['input'] == appended['input'][:2] == rewritten['input'][:2]
    assert seed['tools'] == appended['tools'] == rewritten['tools']
    assert appended['input'][:-2] == rewritten['input'][:-1]
    assert after == expected and before['channel_id'] != after['channel_id']
    assert math.isclose(usage_cost({'input_tokens': TARGET, 'output_tokens': 0,
        'input_tokens_details': {'cached_tokens': 0, 'cache_write_tokens': TARGET}}, TARGET)['usd'], .0625)
    assert math.isclose(usage_cost({'input_tokens': TARGET, 'output_tokens': 0,
        'input_tokens_details': {'cached_tokens': TARGET, 'cache_write_tokens': 0}}, TARGET)['usd'], .005)
    print('Qualified exact-prefix fixtures, routing assertions, and long-context pricing.')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--qualify', action='store_true')
    parser.add_argument('--budget-usd', type=float)
    parser.add_argument('--output', type=Path)
    parser.add_argument('--seed-run', type=Path, help='use a recorded seed for the follow-ups')
    parser.add_argument('--append-developer', action='store_true',
                        help='probe only the developer role using a recorded seed')
    args = parser.parse_args()
    if args.qualify:
        qualification()
        return
    key = os.getenv('OPENAI_API_KEY')
    if not key or not (args.output and args.budget_usd and math.isfinite(args.budget_usd) and args.budget_usd > 0):
        parser.error('live mode requires OPENAI_API_KEY, a new --output and a positive --budget-usd')
    if args.append_developer and not args.seed_run:
        parser.error('--append-developer requires --seed-run')
    arms = ['append-developer'] if args.append_developer else ['append', 'rewrite']
    recorded_seed = None
    if args.seed_run:
        events = [json.loads(line) for line in (args.seed_run / 'exchanges.jsonl').open()]
        prior_request = next(event['body'] for event in events if event['event'] == 'request' and event['arm'] == 'seed')
        seed_event = next(event for event in events if event['event'] == 'response' and event['arm'] == 'seed')
        fixture = next(event for event in events if event['event'] == 'fixture')
        background = (args.seed_run / 'archive.txt').read_text()
        namespace = prior_request['prompt_cache_key']
        if (hashlib.sha256(background.encode()).hexdigest() != fixture['sha256'] or
                prior_request != request('seed', namespace, background)[0] or
                seed_event['reported_model'] != MODEL or events[-1]['uncertain_usd'] != 0):
            parser.error('recorded seed does not match the frozen request, fixture, or accounting')
        recorded_seed = (seed_event['body'], seed_event['passed'])
    else:
        namespace = 'zenloop-500k-' + secrets.token_hex(6)
    args.output.mkdir(parents=True, exist_ok=False)
    connection = http.client.HTTPSConnection('api.openai.com', timeout=180)
    headers = {'Authorization': 'Bearer ' + key, 'Content-Type': 'application/json'}
    results = {'status': 'completed', 'usd': 0, 'uncertain_usd': 0, 'requests': []}
    deadline = time.monotonic() + 850
    log = (args.output / 'exchanges.jsonl').open('x', buffering=1)

    def record(**event):
        log.write(json.dumps(event) + '\n')

    def post(path, body):
        payload = json.dumps(body, ensure_ascii=False).encode()
        started = time.perf_counter()
        connection.request('POST', path, body=payload, headers=headers)
        response = connection.getresponse()
        raw = response.read()
        elapsed = time.perf_counter() - started
        if response.status != 200:
            try:
                code = json.loads(raw).get('error', {}).get('code')
            except ValueError:
                code = None
            # Provider error text can include account information. Only emit the status and short code.
            safe_code = code if isinstance(code, str) and code.replace('_', '').isalnum() and len(code) < 48 else ''
            raise RuntimeError(f'HTTP {response.status} {safe_code}'.rstrip())
        return json.loads(raw), elapsed

    def count(body):
        inputs = {k: body[k] for k in ('model', 'instructions', 'input', 'tools', 'parallel_tool_calls', 'reasoning')}
        response, elapsed = post('/v1/responses/input_tokens', inputs)
        tokens = response['input_tokens']
        if type(tokens) is not int or tokens <= 0:
            raise RuntimeError('invalid token count')
        record(event='count', input=tokens, seconds=elapsed)
        return tokens

    def generate(mode, background, history):
        body, expected = request(mode, namespace, background, history)
        tokens = count(body)
        if not TARGET - 2500 <= tokens <= TARGET + 2500:
            raise RuntimeError(f'{mode} fixture count out of range: {tokens}')
        bound = tokens + 2048
        reservation = (bound * RATES['cache_write'] + MAX_OUTPUT * RATES['output']) / 1_000_000
        if results['usd'] + reservation > args.budget_usd or time.monotonic() > deadline:
            raise RuntimeError(f'{mode} would exceed the authorized reservation or deadline')
        record(event='request', arm=mode, at=datetime.now(timezone.utc).isoformat(),
               reserved_usd=reservation, body=body)
        results['uncertain_usd'] = reservation
        print(f'{mode}: dispatching {tokens:,} input tokens', flush=True)
        response, elapsed = post('/v1/responses', body)
        reported = response['model']
        if (response['service_tier'] != 'flex' or
                not (reported == MODEL or reported.startswith(MODEL + '-')) or
                (results['requests'] and reported != results['requests'][0]['reported_model'])):
            raise RuntimeError('unexpected model or service tier')
        accounted = usage_cost(response['usage'], bound)
        results['uncertain_usd'] = 0
        results['usd'] += accounted['usd']
        row = {'arm': mode, 'counted_input': tokens, 'reported_model': reported,
               'seconds': elapsed, **accounted}
        calls = [item for item in response['output'] if item['type'] == 'function_call']
        try:
            passed = (response['status'] == 'completed' and len(calls) == 1 and
                      calls[0]['name'] == 'publish' and json.loads(calls[0]['arguments']) == expected)
        except (KeyError, ValueError):
            passed = False
        results['requests'].append({**row, 'passed': passed})
        record(event='response', **row, passed=passed, body=response)
        print({**row, 'passed': passed}, flush=True)
        return response, passed

    try:
        record(event='run', at=datetime.now(timezone.utc).isoformat(), model=MODEL, tier='flex',
               rates=RATES, budget=args.budget_usd,
               order=arms if recorded_seed else ['seed', *arms],
               seed_run=str(args.seed_run) if recorded_seed else None,
               runner_sha256=hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
               revision=subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=ROOT, text=True).strip(),
               dirty=bool(subprocess.check_output(['git', 'status', '--porcelain'], cwd=ROOT)))
        if recorded_seed:
            seed, passed = recorded_seed
        else:
            corpus = archive()
            size = 2_150_000
            for _ in range(5):
                background = corpus[:size].rsplit('\n\n', 1)[0]
                tokens = count(request('seed', namespace, background)[0])
                if TARGET - 750 <= tokens <= TARGET + 750:
                    break
                size = min(len(corpus), round(size * TARGET / tokens))
            else:
                raise RuntimeError('could not calibrate 500k input')
            record(event='fixture', sha256=hashlib.sha256(background.encode()).hexdigest(),
                   bytes=len(background.encode()), input=tokens)
            (args.output / 'archive.txt').write_text(background)
            seed, passed = generate('seed', background, ())
        calls = [item for item in seed['output'] if item['type'] == 'function_call']
        if len(calls) != 1:
            raise RuntimeError('seed did not supply a single tool call to replay')
        output = 'accepted' if passed else 'rejected: supply only the ticket identifier in the ticket field'
        history = [request('seed', namespace, background)[0]['input'][-1], *seed['output'],
                   {'type': 'function_call_output', 'call_id': calls[0]['call_id'], 'output': output}]
        for arm in arms:
            generate(arm, background, history)
    except (RuntimeError, OSError, http.client.HTTPException, KeyError, ValueError, TypeError) as error:
        reason = str(error) if isinstance(error, RuntimeError) else type(error).__name__
        results['status'] = reason
        print(f'Stopped: {reason}', flush=True)
    finally:
        connection.close()
        record(event='finish', **results)
        log.close()
        (args.output / 'results.json').write_text(json.dumps(results, indent=2) + '\n')
    if results['status'] != 'completed':
        parser.exit(1)


if __name__ == '__main__':
    main()
