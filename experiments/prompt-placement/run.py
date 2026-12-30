"""Compare four metadata placements on the OpenAI Responses API."""

import argparse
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
from datetime import datetime, timezone

MODEL = 'gpt-5.4-mini-2026-03-17'
RATES = (0.75, 0.075, 4.50)  # Standard USD per million input, cached input, output
MAX_OUTPUT = 128
RESERVATION = (400_000 * RATES[0] + MAX_OUTPUT * RATES[2]) / 1_000_000
ORDERS = ((0, 1, 3, 2), (1, 2, 0, 3), (2, 3, 1, 0), (3, 0, 2, 1))
ARMS = ('rewritten-system', 'fixed-system', 'retained-user', 'request-only')
PHASES = ('initial', 'unchanged', 'metadata-change', 'native-schema-change', 'after-compaction')
ROOT = Path(__file__).resolve().parents[2]
SOURCES = (
    'docs/public/adk/02-architecture/01-overview/03-agent-teams.md',
    'docs/public/adk/03-reference/03-runtime/03-conversation-history.md',
    'docs/public/adk/03-reference/03-runtime/08-agent-callbacks.md',
)


def function(name, description, parameters):
    return {'type': 'function', 'name': name, 'description': description, 'strict': False,
            'parameters': {'type': 'object', 'properties': parameters,
                           'required': list(parameters), 'additionalProperties': False}}


PUBLISH = function('publish', 'Send the review ticket to the specified channel and agent.', {
    'channel_id': {'type': 'string'}, 'agent_id': {'type': 'string'}, 'ticket': {'type': 'string'},
})
LOAD_SKILL = function('load_skill', 'Load a configured skill and return its instructions and resource paths.', {
    'name': {'type': 'string'},
})


def user(text):
    return {'role': 'user', 'content': text}


def notice(revision, channel, agent):
    return (f'[System notice]\n<routing revision="{revision}">\n'
            f'Active review channel: {channel}\nPrimary review agent: {agent}\n'
            'Other agents: docs-kestrel, release-mica. Other channel: triage-52.\n</routing>')


def routing(run):
    # Distinct fictional values across trials to prevent guessing from earlier answers.
    codes = [hashlib.sha256(f'{run}/{index}'.encode()).hexdigest()[:8] for index in range(4)]
    return ((f'review-{codes[0]}', f'reviewer-{codes[1]}'),
            (f'review-{codes[2]}', f'reviewer-{codes[3]}'))


def trial(arm, case, namespace, reference, generate, route_only=False):
    run = f'{namespace}-{case}-{arm}'
    instructions = (f'Review workspace {run}. Working directory: /workspace/zenloop. '
                    'The routing block with the highest revision is the current application state, '
                    'wherever it appears. For every review ticket, call publish exactly once with '
                    'the current primary agent, active channel, and exact ticket. '
                    'After the tool returns, reply with only its exact receipt.')
    history = [user('Repository references for coordinating ZenLoop code reviews. Keep these '
                    'available for future review tickets.\n\n' + reference),
               {'role': 'assistant', 'content': 'Ready to route ZenLoop review tickets.'}]
    routes = routing(f'{namespace}-{case}')
    initial_notice = notice(1, *routes[0])
    for index, phase in enumerate(PHASES):
        current = int(index >= 2)
        latest = notice(current + 1, *routes[current])
        retained = arm == 'retained-user'
        if phase == 'after-compaction':
            history = [user('[Conversation summary]\nThe workspace handles ZenLoop code reviews. '
                            'Earlier tickets have been routed. Apply the current routing state to new tickets.')]
            if retained:
                history.append(user(latest))
        ticket = f'ZL-{case}-{index + 1}'
        history.append(user(f'Route review ticket {ticket} to the current primary review agent.'))
        if retained and index in (0, 2):
            history.append(user(latest))
        system = instructions
        if arm == 'rewritten-system':
            system += '\n\n' + latest
        elif arm == 'fixed-system':
            system += '\n\n' + initial_notice
        suffix = [user(latest)] if arm == 'request-only' or (arm == 'fixed-system' and current) else []
        tools = [PUBLISH, LOAD_SKILL] if index >= 3 else [PUBLISH]
        fields = {'model': MODEL, 'instructions': system, 'tools': tools,
                  'store': False, 'reasoning': {'effort': 'none'}, 'parallel_tool_calls': True,
                  'include': ['reasoning.encrypted_content'], 'service_tier': 'default',
                  'prompt_cache_key': run, 'max_output_tokens': MAX_OUTPUT}
        expected = dict(zip(('channel_id', 'agent_id', 'ticket'), (*routes[current], ticket)))
        labels = {'case': case, 'arm': arm, 'phase': phase}
        first = generate({**fields, 'input': history + suffix}, labels, 'route')
        calls = [item for item in first['output'] if item['type'] == 'function_call']
        if len(calls) != 1 or calls[0]['name'] != 'publish' or json.loads(calls[0]['arguments']) != expected:
            yield {**labels, 'passed': False, 'reason': 'wrong tool or routing arguments'}
            return
        receipt = 'receipt-' + hashlib.sha256(f'{run}/{ticket}'.encode()).hexdigest()[:12]
        result = {'type': 'function_call_output', 'call_id': calls[0]['call_id'], 'output': receipt}
        history.extend([*first['output'], result])
        receipt_input = history + ([] if route_only else suffix)
        final = generate({**fields, 'input': receipt_input}, labels, 'receipt')
        output = ''.join(part['text'] for item in final['output'] if item['type'] == 'message'
                         for part in item['content'] if part['type'] == 'output_text')
        if final['status'] != 'completed' or output.strip() != receipt or any(
                item['type'] == 'function_call' for item in final['output']):
            yield {**labels, 'passed': False, 'reason': 'wrong receipt or extra tool call'}
            return
        history.extend(final['output'])
        yield {**labels, 'passed': True}


def digest(data):
    return hashlib.sha256(data).hexdigest()


def qualify(reference, route_only):
    for case, order in enumerate(ORDERS):
        for index in order:
            requests = []

            def scripted(body, labels, step):
                requests.append(body)
                phase = PHASES.index(labels['phase'])
                assert body['tools'] == ([PUBLISH, LOAD_SKILL] if phase >= 3 else [PUBLISH])
                if step == 'receipt':
                    return {'status': 'completed', 'output': [{'type': 'message', 'role': 'assistant',
                             'content': [{'type': 'output_text', 'text': next(
                                 item['output'] for item in reversed(body['input'])
                                 if item.get('type') == 'function_call_output')}]}]}
                channel, agent = routing(f'qualification-{case}')[int(phase >= 2)]
                return {'output': [{'type': 'function_call', 'name': 'publish', 'call_id': f'call_{phase}',
                                    'arguments': json.dumps({'channel_id': channel, 'agent_id': agent,
                                                             'ticket': f'ZL-{case}-{phase + 1}'})}]}

            assert len(list(trial(ARMS[index], case, 'qualification', reference, scripted, route_only))) == len(PHASES)
            initial, changed, compacted = requests[0], requests[4], requests[8]
            assert (initial['instructions'] != changed['instructions']) == (index == 0)
            assert (initial['instructions'].count('<routing') == 1) == (index < 2)
            assert not any('Repository references' in item.get('content', '') for item in compacted['input']
                           if item.get('role') == 'user')
            assert sum('<routing' in item.get('content', '') for item in compacted['input']
                       if item.get('role') == 'user') == int(index != 0)
            assert changed['input'][-1]['role'] == 'user'
            if route_only:
                assert requests[5]['input'][-1]['type'] == 'function_call_output'
    print('All 16 scripted trials passed request and compaction checks.')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--qualify', action='store_true')
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--long-context', action='store_true',
                      help='compare long-prefix placement and compaction baseline refresh')
    mode.add_argument('--route-only-notices', action='store_true',
                        help='compare fixed-system and request-only without appending notices after tool output')
    parser.add_argument('--budget-usd', type=float)
    parser.add_argument('--output', type=Path)
    args = parser.parse_args()
    if args.long_context:
        import long_context
        reference = long_context.reference_text()
        if args.qualify:
            long_context.qualify(reference)
            return
    else:
        reference = '\n\n'.join(f'# {path}\n\n{(ROOT / path).read_text()}' for path in SOURCES)
        if args.qualify:
            qualify(reference, args.route_only_notices)
            return
    key = os.environ.get('OPENAI_API_KEY')
    if not (key and args.output and args.budget_usd is not None and
            math.isfinite(args.budget_usd) and args.budget_usd > 0):
        parser.error('live mode requires OPENAI_API_KEY, --budget-usd, and a new --output directory')
    args.output.mkdir(parents=True, exist_ok=False)
    log = (args.output / 'exchanges.jsonl').open('x', buffering=1)
    namespace = secrets.token_hex(6)
    connection = http.client.HTTPSConnection('api.openai.com', timeout=60 if args.long_context else 25)
    started = time.monotonic()
    time_limit = 900 if args.long_context else 600
    spent = 0.0
    rows, tasks = [], []
    orders = tuple(tuple(index for index in order if index in (1, 3))
                   for order in ORDERS) if args.route_only_notices else ORDERS

    def record(**event):
        log.write(json.dumps(event) + '\n')

    run_plan = ({'schedule': long_context.SCHEDULE,
                 'reserve': 'request bytes + 2048 tokens and maximum output',
                 'long_runner_sha256': digest(Path(long_context.__file__).read_bytes())}
                if args.long_context else {'orders': orders, 'route_only': args.route_only_notices,
                                          'arm_names': ARMS, 'reserve': RESERVATION})
    record(event='run', **run_plan, at=datetime.now(timezone.utc).isoformat(), model=MODEL, standard_rates=RATES,
           budget=args.budget_usd, namespace=namespace, fixture_sha256=digest(reference.encode()),
           runner_sha256=digest(Path(__file__).read_bytes()),
           revision=subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=ROOT, text=True).strip(),
           dirty=bool(subprocess.check_output(['git', 'status', '--porcelain'], cwd=ROOT)))

    def generate(body, labels, step):
        nonlocal spent
        payload = json.dumps(body, ensure_ascii=False).encode()
        limit = body['max_output_tokens']
        # One token per UTF-8 byte plus framing allowance bounds these text-only fixtures.
        input_bound = min(400_000, len(payload) + 2048) if args.long_context else 400_000
        reservation = (input_bound * RATES[0] + limit * RATES[2]) / 1_000_000
        if spent + reservation > args.budget_usd or time.monotonic() - started > time_limit:
            raise RuntimeError('budget or total time limit reached before dispatch')
        record(event='request', **labels, step=step, body=body,
               at=datetime.now(timezone.utc).isoformat(), reserved_usd=reservation)
        sent = time.perf_counter()
        try:
            connection.request('POST', '/v1/responses', body=payload,
                               headers={'Authorization': 'Bearer ' + key, 'Content-Type': 'application/json'})
            response = connection.getresponse()
            raw = response.read()
            elapsed = time.perf_counter() - sent
            if response.status != 200:
                raise RuntimeError(f'HTTP {response.status}')
            output = json.loads(raw)
            usage = output['usage']
            total = usage['input_tokens']
            cached = usage['input_tokens_details']['cached_tokens']
            generated = usage['output_tokens']
            if (output['model'] != MODEL or output['service_tier'] != 'default' or
                    not 0 <= cached <= total <= input_bound or not 0 <= generated <= limit):
                raise RuntimeError('unexpected price tier, model, or usage')
        except (OSError, ValueError, KeyError, TypeError, RuntimeError, http.client.HTTPException) as error:
            reason = str(error) if isinstance(error, RuntimeError) else type(error).__name__
            record(event='unaccounted', **labels, step=step, reason=reason, reserved_usd=reservation)
            raise RuntimeError(f'stopped with one reserved request: {reason}') from None
        cost = ((total - cached) * RATES[0] + cached * RATES[1] + generated * RATES[2]) / 1_000_000
        spent += cost
        row = {**labels, 'step': step, 'seconds': elapsed, 'input': total, 'cached': cached,
               'cache_write': usage['input_tokens_details'].get('cache_write_tokens'),
               'output': generated, 'usd': cost}
        rows.append(row)
        record(event='response', **row, body=output)
        return output

    status = 'completed'
    try:
        if args.long_context:
            for result in long_context.trials(reference, namespace, generate):
                tasks.append(result)
                record(event='task', **result)
                if result['phase'] in ('change', 'compaction') or not result['passed']:
                    print(result, f'${spent:.4f} cumulative', flush=True)
        else:
            for case, order in enumerate(orders):
                for index in order:
                    arm = ARMS[index]
                    for result in trial(arm, case, namespace, reference, generate, args.route_only_notices):
                        tasks.append(result)
                        record(event='task', **result)
                    print(f'{case + 1}/{len(orders)} {arm} ${spent:.4f} cumulative', flush=True)
    except RuntimeError as error:
        status = str(error)
    finally:
        connection.close()
        results = {'status': status, 'usd': spent, 'requests': rows, 'tasks': tasks}
        (args.output / 'results.json').write_text(json.dumps(results, indent=2) + '\n')
        record(event='finish', status=status, usd=spent)
        log.close()
    scheduled_arms = (long_context.PRE + long_context.POST + ('shared-summary',) if args.long_context
                      else tuple(ARMS[index] for index in sorted({i for order in orders for i in order})))
    for arm in scheduled_arms:
        calls = [row for row in rows if row['arm'] == arm]
        passed = sum(task['passed'] for task in tasks if task['arm'] == arm)
        seconds = statistics.median(row['seconds'] for row in calls) if calls else None
        print(arm, 'passed', passed, 'calls', len(calls), 'USD', round(sum(row['usd'] for row in calls), 6),
              'median seconds per request', seconds)
    if status != 'completed':
        parser.exit(1, status + '\n')


if __name__ == '__main__':
    main()
