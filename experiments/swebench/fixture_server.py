"""Scripted native Anthropic endpoint for real-CLI wiring qualification.

This is a fixture, not inference: four generation rounds request a real file
read, targeted edit, Python test command, and completion. Its assertions inspect
actual feedback on the following request. It never contacts an upstream service.
"""

import http.server
import json
import threading

from adapters import MODEL, MAX_OUTPUT_TOKENS

SOURCE = 'def value():\n    return 1\n'
FIXED_SOURCE = 'def value():\n    return 2\n'
TEST = 'import unittest\nfrom demo import value\n\nclass DemoTest(unittest.TestCase):\n    def test_value(self):\n        self.assertEqual(value(), 2)\n'
PROMPT = 'Fix demo.py so value() returns 2. Read it first, edit it, and run python3 -m unittest -v test_demo.py. Report the result.'


def _text(content):
    if isinstance(content, str):
        return content
    return '\n'.join(block.get('text', '') for block in content if block.get('type') == 'text')


class FixtureServer:
    """One fixture server per CLI invocation; inspect errors even if CLI exits 0."""

    def __init__(self, harness, key='swebench-fixture-key', bind='127.0.0.1'):
        if harness not in ('zenloop', 'pi', 'claude'):
            raise ValueError('unknown fixture harness')
        self.harness, self.key = harness, key
        self.requests, self.errors = [], []
        self._previous = None
        self._lock = threading.Lock()
        owner = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def do_GET(self):
                self.send_json({'data': [{'id': MODEL, 'type': 'model', 'display_name': 'Sonnet 4.5',
                                         'created_at': '2025-09-29T00:00:00Z'}],
                                'has_more': False, 'first_id': MODEL, 'last_id': MODEL})

            def do_POST(self):
                try:
                    body = json.loads(self.rfile.read(int(self.headers.get('Content-Length', '0'))))
                    if self.path.split('?')[0] == '/v1/messages/count_tokens':
                        if body.get('model') != MODEL:
                            raise ValueError('token-count model mismatch')
                        self.send_json({'input_tokens': 100})
                        return
                    if self.path.split('?')[0] != '/v1/messages':
                        raise ValueError('unexpected endpoint: ' + self.path)
                    auth = self.headers.get('x-api-key') or self.headers.get('Authorization', '').removeprefix('Bearer ')
                    if auth != owner.key:
                        raise ValueError('fixture credential missing')
                    with owner._lock:
                        payload = owner.respond(body)
                    if body.get('stream'):
                        self.send_stream(payload)
                    else:
                        self.send_json(payload)
                except (ValueError, KeyError, TypeError, AssertionError) as exc:
                    with owner._lock:
                        owner.errors.append(str(exc))
                    self.send_json({'type': 'error', 'error': {'type': 'invalid_request_error', 'message': str(exc)}}, 400)

            def send_json(self, payload, status=200):
                data = json.dumps(payload).encode()
                self.send_response(status)
                self.send_header('Content-Type', 'application/json')
                self.send_header('Content-Length', str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def send_stream(self, payload):
                start = {**payload, 'content': [], 'stop_reason': None, 'stop_sequence': None,
                         'usage': {'input_tokens': 100, 'output_tokens': 0}}
                events = [('message_start', {'type': 'message_start', 'message': start})]
                for index, block in enumerate(payload['content']):
                    native = {**block}
                    if block['type'] == 'tool_use':
                        native['input'] = {}
                        delta = {'type': 'input_json_delta', 'partial_json': json.dumps(block['input'])}
                    else:
                        native['text'] = ''
                        delta = {'type': 'text_delta', 'text': block['text']}
                    events += [('content_block_start', {'type': 'content_block_start', 'index': index, 'content_block': native}),
                               ('content_block_delta', {'type': 'content_block_delta', 'index': index, 'delta': delta}),
                               ('content_block_stop', {'type': 'content_block_stop', 'index': index})]
                events += [('message_delta', {'type': 'message_delta',
                            'delta': {'stop_reason': payload['stop_reason'], 'stop_sequence': None},
                            'usage': {'output_tokens': 20}}), ('message_stop', {'type': 'message_stop'})]
                data = ''.join('event: ' + event + '\ndata: ' + json.dumps(value) + '\n\n'
                               for event, value in events).encode()
                self.send_response(200)
                self.send_header('Content-Type', 'text/event-stream')
                self.send_header('Content-Length', str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        self.server = http.server.ThreadingHTTPServer((bind, 0), Handler)
        self.server.daemon_threads = True
        self.thread = threading.Thread(target=lambda: self.server.serve_forever(poll_interval=0.05), daemon=True)

    @property
    def port(self):
        return self.server.server_address[1]

    @property
    def url(self):
        return 'http://127.0.0.1:' + str(self.port)

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *_args):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=5)

    def respond(self, body):
        """Validate every model request before selecting the next fixture action."""
        if body.get('model') != MODEL or body.get('max_tokens') != MAX_OUTPUT_TOKENS:
            raise ValueError('model or output budget mismatch')
        thinking = body.get('thinking', {})
        if thinking and thinking.get('type') != 'disabled':
            raise ValueError('thinking must be disabled')
        if self.key in json.dumps(body):
            raise ValueError('credential appeared in request body')
        if not body.get('system'):
            raise ValueError('native system prompt is missing')
        messages = body.get('messages', [])
        if not messages or PROMPT not in _text(messages[0].get('content', [])):
            raise ValueError('fixture prompt missing or changed')
        names = {tool['name']: tool for tool in body.get('tools', [])}
        steps = [('Read', {'file_path': '/testbed/demo.py'}),
                 ('Edit', {'file_path': '/testbed/demo.py', 'old_string': 'return 1', 'new_string': 'return 2'}),
                 ('Bash', {'command': 'python3 -m unittest -v test_demo.py'})]
        if self.harness != 'claude':
            steps = [('read', {'path': '/testbed/demo.py'}),
                     ('edit', {'path': '/testbed/demo.py', 'old_string': 'return 1', 'new_string': 'return 2'}),
                     ('bash', {'command': 'python3 -m unittest -v test_demo.py'})]
            if self.harness == 'pi':
                steps[1] = ('edit', {'path': '/testbed/demo.py',
                                   'edits': [{'oldText': 'return 1', 'newText': 'return 2'}]})
        stage = len(self.requests)
        if stage >= 4:
            raise ValueError('unexpected extra generation request')
        if stage:
            results = [block for message in messages if message.get('role') == 'user'
                       and isinstance(message.get('content'), list)
                       for block in message['content'] if block.get('type') == 'tool_result']
            feedback = next((r for r in results if r.get('tool_use_id') == self._previous), None)
            if feedback is None or feedback.get('is_error'):
                raise ValueError('missing or failed tool result')
            text = _text(feedback.get('content', []))
            if stage == 1 and ('def value():' not in text or 'return 1' not in text):
                raise ValueError('read did not return original file')
            if stage == 3 and ('Ran 1 test' not in text or 'OK' not in text):
                raise ValueError('test command did not actually pass')
        self.requests.append(body)
        if stage < len(steps):
            name, args = steps[stage]
            if name not in names:
                raise ValueError('expected native tool unavailable: ' + name)
            self._previous = 'fixture-call-' + str(stage)
            content = [{'type': 'tool_use', 'id': self._previous, 'name': name, 'input': args}]
            stop = 'tool_use'
        else:
            content, stop = [{'type': 'text', 'text': 'Fixed value() and verified one passing test.'}], 'end_turn'
        return {'id': 'fixture-message-' + str(stage), 'type': 'message', 'role': 'assistant',
                'model': MODEL, 'content': content, 'stop_reason': stop, 'stop_sequence': None,
                'usage': {'input_tokens': 100, 'output_tokens': 20}}

    def assert_complete(self):
        if self.errors or len(self.requests) != 4:
            raise ValueError('fixture failed: ' + '; '.join(self.errors or ['expected four generation requests']))
