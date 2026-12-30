import io
import json
from pathlib import Path
import re
import tempfile
import time
import unittest

import run as bench


class BenchmarkTest(unittest.TestCase):
    def run_trial(self, provider, arm):
        exchanges = []

        def scripted(body, phase, step):
            exchanges.append((phase, step, body))
            self.assertNotIn('previous_interaction_id', body)
            if provider != 'anthropic':
                self.assertFalse(body['store'])
            history = body['messages'] if provider == 'anthropic' else body['input']
            newest = next(i for i in range(len(history) - 1, -1, -1)
                          if 'Get a current ' in bench.dumped(history[i]))
            user = bench.dumped(history[newest])
            purpose = 'shipping' if 'shipping' in user else 'product'
            ticket = re.search(r'AUDIT-[0-9a-f]{10}', user)[0]
            tool = 'catalog_' + purpose
            receipt = re.search(r'accepted-[0-9a-f]{20}', bench.dumped(history[newest + 1:]))
            if provider == 'google':
                tools = body['tools']
                if arm == 'server':
                    self.assertEqual(tools[0], {'type': 'tool_search'})
                    self.assertTrue(all(t['defer_loading'] for t in tools[1:]))
                elif arm == 'client-keep' and phase in ('compacted', 'followup'):
                    self.assertEqual(tools[0], bench.SEARCH)
                    self.assertIn(bench.PRODUCT, tools[1:])
                elif arm != 'leading':
                    self.assertEqual(tools, [bench.SEARCH])
                if receipt:
                    return {'status': 'completed', 'steps': [{'type': 'model_output', 'content': [{'type': 'text', 'text': receipt[0]}]}]}
                if arm != 'server' and not any(t.get('name') == tool for t in tools) and not any(
                        step.get('type') == 'function_result' and step.get('name') == 'search_tools' and
                        any(candidate.get('name') == tool for candidate in step['result']) for step in history):
                    return {'steps': [{'type': 'function_call', 'id': f'search-{phase}', 'name': 'search_tools',
                                       'signature': f'signed-search-{phase}', 'arguments': {'filter': purpose}}]}
                items = [{'type': 'function_call', 'id': f'tool-{phase}', 'name': tool,
                          'signature': f'signed-call-{phase}', 'arguments': {'ticket': ticket}}]
                if arm == 'server' and phase in ('first', 'change'):
                    definition = next(t for t in tools if t.get('name') == tool)
                    items[:0] = [{'type': 'tool_search_call', 'id': 'hosted-' + phase, 'signature': 'signed'},
                                 {'type': 'tool_search_result', 'call_id': 'hosted-' + phase,
                                  'signature': 'signed-result', 'result': [definition]}]
                return {'steps': items}
            if provider == 'openai':
                if receipt:
                    return {'status': 'completed', 'output': [{'type': 'message', 'content': [{'type': 'output_text', 'text': receipt[0]}]}]}
                return {'output': [{'type': 'function_call', 'name': tool, 'call_id': 'call-' + phase,
                                    'arguments': json.dumps({'ticket': ticket})}]}
            if receipt:
                return {'stop_reason': 'end_turn', 'content': [{'type': 'text', 'text': receipt[0]}]}
            blocks = [{'type': 'tool_use', 'name': tool, 'id': 'call-' + phase, 'input': {'ticket': ticket}}]
            if phase == 'first':
                blocks[:0] = [{'type': 'server_tool_use', 'name': bench.ANTHROPIC_SEARCH['name'], 'id': 'server-first',
                               'input': {'query': purpose}},
                              {'type': 'tool_search_tool_result', 'tool_use_id': 'server-first', 'content': {
                                  'type': 'tool_search_tool_search_result', 'tool_references': [
                                      {'type': 'tool_reference', 'tool_name': tool}]}}]
            return {'content': blocks}

        rows = list(bench.trial(provider, 'fixture-model', 'default', 'fixed/' + arm, arm, 'fixture archive', scripted))
        self.assertEqual([row['phase'] for row in rows], list(bench.PHASES))
        self.assertTrue(all(row['success'] and row['executions'] == 1 for row in rows))
        return rows, {(phase, step): req for phase, step, req in exchanges}

    def test_retrieval_and_wire_prefixes(self):
        for arm in bench.MATRICES['retrieval']['google']:
            with self.subTest(arm=arm):
                rows, requests = self.run_trial('google', arm)
                initial, warm = (requests[(phase, 0)] for phase in ('first', 'unchanged'))
                self.assertEqual(warm['input'][:len(initial['input'])], initial['input'])
                self.assertEqual(warm['tools'], initial['tools'])
                self.assertEqual(rows[1]['client_searches'] + rows[1]['server_searches'], 0)
                self.assertEqual(rows[0]['server_searches'], int(arm == 'server'))
                self.assertEqual(rows[0]['client_searches'], int(arm == 'client'))
                if arm == 'server':
                    self.assertEqual(requests['first', 1]['input'][-3]['signature'], 'signed-result')
                if arm == 'client':
                    call, result = requests['first', 1]['input'][-2:]
                    self.assertEqual(call['signature'], 'signed-search-first')
                    self.assertEqual(call['id'], result['call_id'])
                    self.assertEqual(result['result'], [bench.PRODUCT])
                self.assertEqual(requests['change', 0]['tools'] == initial['tools'], arm == 'client')

    def test_directory_and_native_mutation(self):
        for arm in bench.MATRICES['directory']['google']:
            _, req = self.run_trial('google', arm)
            self.assertEqual(req['first', 0]['system_instruction'] == req['change', 0]['system_instruction'],
                             arm == 'directory-append')
            self.assertEqual(req['first', 0]['tools'], req['change', 0]['tools'])
            self.assertEqual(any(bench.directory(2) in bench.dumped(m) for m in req['change', 0]['input']),
                             arm == 'directory-append')
        for provider in bench.MATRICES['mutation']:
            for arm in bench.MATRICES['mutation'][provider]:
                rows, req = self.run_trial(provider, arm)
                initial, changed = (req[phase, 0] for phase in ('first', 'change'))
                self.assertEqual(initial['tools'] == changed['tools'], arm == 'inline')
                if provider == 'openai':
                    self.assertEqual(any(x.get('type') == 'additional_tools' for x in changed['input']), arm == 'inline')
                else:
                    self.assertEqual(rows[0]['server_searches'], 1)
                    self.assertEqual(req['first', 1]['messages'][-2]['content'][1]['tool_use_id'], 'server-first')
                    if arm == 'inline':
                        self.assertEqual(changed['messages'][-2]['role'], 'user')
                        block = changed['messages'][-1]['content'][0]
                        self.assertEqual(block['type'], 'tool_addition')
                        self.assertEqual(block['tool']['definition']['name'], 'catalog_shipping')
                    else:
                        self.assertEqual(changed['tools'][-1]['name'], 'catalog_shipping')

    def test_compaction_reseeds_retained_schemas(self):
        for arm in bench.MATRICES['compaction']['google']:
            rows, req = self.run_trial('google', arm)
            history = req['compacted', 0]['input']
            self.assertNotIn('fixture archive', bench.dumped(history))
            self.assertEqual(rows[3]['client_searches'], int(arm == 'client-reload'))
            self.assertFalse(any(step.get('type') in ('function_call', 'function_result') for step in history))
            self.assertEqual(bench.PRODUCT in req['compacted', 0]['tools'], arm == 'client-keep')

    def test_usage_and_admission_stop(self):
        response = {'steps': [{'type': 'tool_search_call'}], 'usage': dict(total_input_tokens=100, total_cached_tokens=60,
                        total_tool_use_tokens=80, total_output_tokens=9, total_thought_tokens=4)}
        counted = bench.usage('google', response)
        self.assertEqual(counted, dict(uncached=40, cached=60, written=0, tool_input=80, output=13))
        prices = dict(provider='google', model='fixture', currency='USD', date='2026-11-29', service_tier='default',
                      input_ceiling=32_000, output_ceiling=512, bound_source='fixture ceiling',
                      tiers=[dict(up_to_input=32_000, uncached=2, cached=1, written=3, output=4)])
        self.assertAlmostEqual(bench.price_usage(counted, prices), (40 * 2 + 60 + 80 * 2 + 13 * 4) / 1_000_000)
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / 'pricing.json'
            path.write_text(json.dumps(prices))
            with self.assertRaises(ValueError):
                bench.load_prices(path, 'google', 'fixture', ['server'], [32_000])
        prices.update(search_input_ceiling=32_000)
        calls = []
        rows = []
        def post(body):
            calls.append(body)
            return {'usage': {}}
        mock = bench.Meter(0.01, time.monotonic() + 10, prices, io.StringIO(), post)
        with self.assertRaisesRegex(bench.BudgetStop, 'before dispatch'):
            mock.request({'arm': 'server'}, {}, 'first', 0, rows)
        self.assertFalse(calls)
        mock.budget = 1
        with self.assertRaisesRegex(bench.BudgetStop, 'Uncertain reservation'):
            mock.request({'arm': 'server'}, {}, 'first', 0, rows)
        self.assertEqual(len(calls), 1)
        self.assertEqual(mock.reserved_unknown, bench.reservation(prices, 'server'))
        self.assertEqual(mock.reserved_unknown, rows[0]['reserved_unknown_usd'])

    def test_schedule_balances_repeats_and_context_sizes(self):
        rows = list(bench.plan('google', 'retrieval', [32000, 128000, 500000], 3))
        self.assertEqual(len(rows), 27)
        self.assertEqual({row['arm'] for row in rows[:3]}, {'server', 'client', 'leading'})
        self.assertEqual({row['arm'] for row in rows[::3]}, {'server', 'client', 'leading'})

    def test_receipt_text_without_tool_execution_fails(self):
        def guessed(body, phase, _):
            ticket = re.search(r'AUDIT-[0-9a-f]{10}', bench.dumped(body['input'][-1]))[0]
            receipt = 'accepted-' + bench.digest(f'fixed/leading/{phase}/catalog_product/{ticket}')[:20]
            return {'status': 'completed', 'steps': [{'type': 'model_output',
                    'content': [{'type': 'text', 'text': receipt}]}]}
        rows = list(bench.trial('google', 'fixture-model', 'default', 'fixed/leading', 'leading', 'archive', guessed))
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]['executions'], 0)
        self.assertFalse(rows[0]['success'])

    def test_warm_cache_requires_a_hit_before_the_followup_tool_result(self):
        tasks = [{'success': True} for _ in bench.PHASES]
        calls = [dict({key: 0 for key in (*bench.USAGE_FIELDS, 'estimated_usd', 'seconds')},
                      phase='unchanged', step=step) for step in (0, 1)]
        calls[1]['cached'] = 100
        sessions = [dict(context_target=32_000, repeat=0, arm=arm, reserved_unknown_usd=0,
                         tasks=tasks, requests=calls) for arm in ('inline', 'leading')]
        self.assertFalse(bench.matched_differences(sessions, 'mutation', 'openai')[0]['warm_cache_observed'])
        calls[0]['cached'] = 100
        self.assertTrue(bench.matched_differences(sessions, 'mutation', 'openai')[0]['warm_cache_observed'])
