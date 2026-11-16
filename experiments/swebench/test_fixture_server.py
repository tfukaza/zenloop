"""Wire fixtures exercise their own assertions without starting a paid model."""

import json
import unittest
import urllib.error
import urllib.request

from adapters import MODEL
from fixture_server import FixtureServer, PROMPT


def request(harness='zenloop'):
    names = ('Read', 'Edit', 'Bash') if harness == 'claude' else ('read', 'edit', 'bash')
    return {'model': MODEL, 'max_tokens': 8192, 'system': 'native prompt',
            'messages': [{'role': 'user', 'content': PROMPT}],
            'tools': [{'name': name, 'input_schema': {'type': 'object'}} for name in names]}


def feedback(body, payload, text):
    body['messages'].append({'role': 'assistant', 'content': payload['content']})
    body['messages'].append({'role': 'user', 'content': [{
        'type': 'tool_result', 'tool_use_id': payload['content'][0]['id'],
        'content': [{'type': 'text', 'text': text}]}]})


class ScriptTests(unittest.TestCase):
    def test_all_native_tool_shapes_require_real_read_and_test_feedback(self):
        for harness in ('zenloop', 'pi', 'claude'):
            with self.subTest(harness=harness), FixtureServer(harness) as fixture:
                body = request(harness)
                first = fixture.respond(body)
                feedback(body, first, '1: def value():\n2:     return 1\n')
                second = fixture.respond(body)
                self.assertIn('edit' if harness != 'claude' else 'Edit', second['content'][0]['name'])
                if harness == 'pi':
                    self.assertEqual(second['content'][0]['input']['edits'],
                                     [{'oldText': 'return 1', 'newText': 'return 2'}])
                feedback(body, second, 'edit applied')
                third = fixture.respond(body)
                feedback(body, third, 'Ran 1 test in 0.001s\n\nOK\n')
                final = fixture.respond(body)
                self.assertEqual(final['stop_reason'], 'end_turn')
                fixture.assert_complete()

    def test_wrong_or_failed_tool_feedback_rejected(self):
        for case in ('wrong id', 'invented read', 'tool error'):
            with self.subTest(case=case), FixtureServer('zenloop') as fixture:
                body = request()
                first = fixture.respond(body)
                feedback(body, first, 'def value():\n    return 1')
                result = body['messages'][-1]['content'][0]
                if case == 'wrong id':
                    result['tool_use_id'] = 'wrong'
                elif case == 'invented read':
                    result['content'][0]['text'] = 'invented'
                else:
                    result['is_error'] = True
                with self.assertRaises(ValueError):
                    fixture.respond(body)

    def test_every_generation_request_checks_model_budget_and_thinking(self):
        for update in ({'model': 'other'}, {'max_tokens': 4096},
                       {'thinking': {'type': 'enabled', 'budget_tokens': 1024}}):
            with self.subTest(update=update), FixtureServer('zenloop') as fixture:
                body = request()
                first = fixture.respond(body)
                feedback(body, first, 'def value():\n    return 1')
                body.update(update)
                with self.assertRaises(ValueError):
                    fixture.respond(body)

    def test_credential_in_prompt_body_is_rejected(self):
        with FixtureServer('zenloop') as fixture:
            body = request()
            body['system'] += fixture.key
            with self.assertRaises(ValueError):
                fixture.respond(body)

    def test_json_and_sse_are_real_anthropic_shapes(self):
        for stream in (False, True):
            with self.subTest(stream=stream), FixtureServer('zenloop') as fixture:
                body = request()
                body['stream'] = stream
                req = urllib.request.Request(fixture.url + '/v1/messages',
                                             json.dumps(body).encode(),
                                             {'Content-Type': 'application/json', 'x-api-key': fixture.key})
                with urllib.request.urlopen(req, timeout=5) as response:
                    data = response.read().decode()
                    if stream:
                        self.assertEqual(response.headers['Content-Type'], 'text/event-stream')
                        events = [json.loads(line[6:]) for line in data.split('\n') if line.startswith('data: ')]
                        self.assertEqual(events[0]['type'], 'message_start')
                        self.assertEqual(events[-1]['type'], 'message_stop')
                        delta = next(e for e in events if e['type'] == 'content_block_delta')
                        self.assertEqual(json.loads(delta['delta']['partial_json'])['path'], '/testbed/demo.py')
                    else:
                        self.assertEqual(json.loads(data)['content'][0]['name'], 'read')
                self.assertFalse(fixture.errors)

    def test_http_error_is_recorded_and_does_not_qualify(self):
        with FixtureServer('zenloop') as fixture:
            body = request()
            body['model'] = 'wrong-model'
            req = urllib.request.Request(fixture.url + '/v1/messages', json.dumps(body).encode(),
                                         {'Content-Type': 'application/json', 'x-api-key': fixture.key})
            with self.assertRaises(urllib.error.HTTPError) as caught:
                urllib.request.urlopen(req, timeout=5)
            self.assertEqual(caught.exception.code, 400)
            self.assertTrue(fixture.errors)
            with self.assertRaises(ValueError):
                fixture.assert_complete()


if __name__ == '__main__':
    unittest.main()
