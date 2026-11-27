"""Offline contracts for the pilot's three native CLI adapters."""

import json
from pathlib import Path
import tempfile
import unittest

import adapters


class ConfigurationTests(unittest.TestCase):
    def test_native_commands_select_same_snapshot_without_prompt_replacement(self):
        for harness in adapters.HARNESSES:
            with self.subTest(harness=harness):
                argv = adapters.command(harness)
                self.assertIn(adapters.MODEL, argv)
                self.assertNotIn('--system-prompt', argv)
                self.assertNotIn('--append-system-prompt', argv)
                self.assertNotIn('--api-key', argv)
                self.assertNotIn('run', argv)
        self.assertIn('--bare', adapters.command('claude'))
        self.assertIn('--no-extensions', adapters.command('pi'))

    def test_configuration_uses_environment_credentials_and_matching_budget(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for harness in adapters.HARNESSES:
                home, workspace = root / harness / 'home', root / harness / 'workspace'
                workspace.mkdir(parents=True)
                adapters.configure(home, workspace, harness)
                for path in home.rglob('*.json'):
                    self.assertNotIn('sk-secret-test', path.read_text())
                if harness == 'zenloop':
                    config = json.loads((workspace / '.zenloop/config.yaml').read_text())
                    self.assertEqual(config['session']['credentials']['anthropic'],
                                     {'source': 'env', 'variable': 'ANTHROPIC_API_KEY'})
                    self.assertEqual(config['defaults']['model']['max_output_tokens'], 8192)
                    self.assertEqual(config['defaults']['skills'], [])
                    self.assertEqual(config['defaults']['subagents'], [])
                elif harness == 'pi':
                    config = json.loads((home / 'pi/models.json').read_text())
                    self.assertEqual(config['providers']['anthropic']['modelOverrides'][adapters.MODEL]['maxTokens'], 8192)
                else:
                    env = adapters.environment(harness)
                    self.assertEqual(env['CLAUDE_CODE_MAX_OUTPUT_TOKENS'], '8192')
                    self.assertEqual(env['MAX_THINKING_TOKENS'], '0')

    def test_unknown_harness_rejected(self):
        for call in (adapters.command, adapters.environment):
            with self.assertRaises(ValueError):
                call('missing')


class EvidenceTests(unittest.TestCase):
    def test_zenloop_counts_are_not_presented_as_native_model_identity(self):
        with tempfile.TemporaryDirectory() as directory:
            output = adapters.extract('zenloop', json.dumps({
                'text': 'done', 'stop_reason': 'complete', 'model_calls': 2,
                'tool_calls': 1, 'usage': {'input_tokens': 30, 'output_tokens': 10}
            }), Path(directory))
            self.assertTrue(output['success'])
            self.assertEqual(output['model_calls'], 2)
            self.assertEqual(output['observed_models'], [])
            self.assertEqual(output['identity_evidence'], 'unavailable')

    def test_pi_does_not_count_streamed_or_turn_end_messages_twice(self):
        message = {'role': 'assistant', 'model': adapters.MODEL, 'stopReason': 'stop',
                   'usage': {'input': 30, 'output': 10, 'cacheRead': 5, 'cacheWrite': 0,
                             'totalTokens': 45}}
        events = [{'type': 'message_start', 'message': message},
                  {'type': 'message_end', 'message': message},
                  {'type': 'turn_end', 'message': message},
                  {'type': 'tool_execution_start', 'toolCallId': 'one'},
                  {'type': 'tool_execution_end', 'toolCallId': 'one'},
                  {'type': 'agent_settled', 'aborted': False}]
        output = adapters.extract('pi', '\n'.join(map(json.dumps, events)))
        self.assertTrue(output['success'])
        self.assertEqual(output['model_calls'], 1)
        self.assertEqual(output['tool_calls'], 1)
        self.assertEqual(output['usage']['input_tokens'], 35)
        self.assertEqual(output['observed_models'], [adapters.MODEL])

    def test_claude_result_and_assistant_records_are_authoritative(self):
        events = [{'type': 'assistant', 'message': {'id': 'a', 'model': adapters.MODEL,
                   'content': [{'type': 'tool_use', 'id': 't'}]}},
                  {'type': 'result', 'subtype': 'success', 'is_error': False,
                   'modelUsage': {adapters.MODEL: {'inputTokens': 30, 'outputTokens': 10,
                                                 'cacheReadInputTokens': 5}},
                   'usage': {'input_tokens': 30, 'output_tokens': 10}}]
        output = adapters.extract('claude', '\n'.join(map(json.dumps, events)))
        self.assertTrue(output['success'])
        self.assertEqual(output['model_calls'], 1)
        self.assertEqual(output['tool_calls'], 1)
        self.assertEqual(output['observed_models'], [adapters.MODEL])

    def test_failure_or_missing_completion_cannot_pass(self):
        examples = [('zenloop', {'stop_reason': 'output_limit', 'text': 'partial'}),
                    ('pi', {'type': 'message_end', 'message': {'role': 'assistant',
                            'model': adapters.MODEL, 'stopReason': 'error', 'errorMessage': 'failed'}}),
                    ('claude', {'type': 'result', 'subtype': 'error_during_execution',
                                'is_error': True}),
                    ('claude', {'type': 'assistant', 'message': {'model': adapters.MODEL}})]
        for harness, event in examples:
            with self.subTest(harness=harness, event=event):
                self.assertFalse(adapters.extract(harness, json.dumps(event))['success'])

    def test_malformed_records_rejected(self):
        for harness in adapters.HARNESSES:
            with self.subTest(harness=harness), self.assertRaises(ValueError):
                adapters.extract(harness, 'not-json')


if __name__ == '__main__':
    unittest.main()
