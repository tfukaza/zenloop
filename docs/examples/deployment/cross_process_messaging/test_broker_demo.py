"""Broker deployment contracts; real Docker qualification is opt-in."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

from ..local_keychain import repository_demo as repository
from . import broker_demo as broker


class EvidenceTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.output = Path(self.temp.name)
        self.messages = {}
        for role, peer, body, received in (
            ('lead', 'worker', 'Review implementation', 'WORKER FINDINGS: zero clamping'),
            ('worker', 'lead', 'WORKER FINDINGS: zero clamping', 'Review implementation')):
            directory = self.output / role
            repository.prepare(directory, 'fixture')
            artifacts = directory / 'artifacts'
            (artifacts / 'transcripts/agent').mkdir(parents=True)
            repository.write_json(artifacts / 'ready.json', {'agent': role + '-agent', 'queue': 'team'})
            repository.write_json(artifacts / 'result.json', {'stop_reason': 'complete', 'text': 'FINAL REPORT README.md stock.go stock_test.go Available(7, 2) = 5 Available(2, 5) = 0'})
            self.messages[role] = [
                {'role': 'user', 'text': peer + '-agent: ' + received},
                {'role': 'assistant', 'tool_calls': [{'id': 'call', 'name': 'publish', 'arguments': {'queue': 'team', 'body': body}}]},
                {'role': 'tool', 'tool_results': [{'call_id': 'call', 'name': 'publish', 'data': {'recipients': 1}, 'error': None}]}]
        for role, files in (('lead', ('README.md',)), ('worker', ('stock.go', 'stock_test.go'))):
            for filename in files:
                text = ''.join(str(i) + ': ' + line + '\n' for i, line in enumerate((repository.FIXTURE / filename).read_text().splitlines(), 1))
                self.messages[role].append({'role': 'tool', 'tool_results': [{'name': 'read', 'error': None, 'data': {'path': filename, 'text': text, 'truncated': False}}]})
        self.save()

    def save(self):
        for role, messages in self.messages.items():
            path = self.output / role / 'artifacts/transcripts/agent/events.jsonl'
            path.write_text(''.join(json.dumps({'message': {'Message': m}}) + '\n' for m in messages))

    def test_valid_evidence(self):
        self.assertEqual(broker.validate(self.output)['status'], 'passed')

    def test_delivery_must_include_original_body_and_sender(self):
        for text in ('worker-agent: invented findings', 'imposter: WORKER FINDINGS: zero clamping'):
            self.messages['lead'][0]['text'] = text
            self.save()
            with self.assertRaisesRegex(ValueError, 'Broker delivery'):
                broker.validate(self.output)

    def test_publication_must_have_successful_receipt(self):
        self.messages['worker'][2]['tool_results'][0]['error'] = {'message': 'denied'}
        self.save()
        with self.assertRaisesRegex(ValueError, 'publication'):
            broker.validate(self.output)

    def test_workspace_cannot_be_changed(self):
        (self.output / 'worker/workspace/stock.go').write_text('invented')
        with self.assertRaisesRegex(ValueError, 'workspace modified'):
            broker.validate(self.output)

    def test_read_results_must_match_fixture_contents(self):
        self.messages['worker'][-1]['tool_results'][0]['data']['text'] = 'invented test coverage'
        self.save()
        with self.assertRaisesRegex(ValueError, 'repository read'):
            broker.validate(self.output)


class RunnerTests(unittest.TestCase):
    def test_paid_gate_precedes_credentials_and_output(self):
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / 'run'
            env = os.environ.copy()
            env.pop('ZENLOOP_LIVE_TESTS', None)
            result = subprocess.run([sys.executable, '-m', broker.__name__, '--output', str(output), '--anthropic-key-file', '/missing/key'], env=env, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('ZENLOOP_LIVE_TESTS', result.stderr)
            self.assertFalse(output.exists())

    def test_failure_interrupt_and_teardown_failures_never_pass(self):
        for failure in (TimeoutError('timeout'), KeyboardInterrupt(), ValueError('failed')):
            with self.subTest(failure=type(failure).__name__), tempfile.TemporaryDirectory() as temp:
                deployment = mock.Mock(output=Path(temp), closed=False)
                deployment.run.side_effect = failure
                deployment.close.side_effect = lambda: setattr(deployment, 'closed', True)
                with mock.patch.object(broker, 'Deployment', return_value=deployment), self.assertRaises(type(failure)):
                    broker.run_demo(temp, 'team', 'broker', fixture=True)
                result = json.loads((Path(temp) / 'validation.json').read_text())
                self.assertEqual(result['status'], 'failed')
                self.assertEqual(result['cleanup'], 'passed')
        with tempfile.TemporaryDirectory() as temp:
            deployment = mock.Mock(output=Path(temp), closed=False)
            deployment.run.return_value = {'status': 'passed'}
            deployment.close.side_effect = ValueError('teardown failed')
            with mock.patch.object(broker, 'Deployment', return_value=deployment), self.assertRaises(ValueError):
                broker.run_demo(temp, 'team', 'broker', fixture=True)
            self.assertEqual(json.loads((Path(temp) / 'validation.json').read_text())['status'], 'failed')

    def test_report_write_failure_is_recorded(self):
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp)
            (output / 'lead/artifacts').mkdir(parents=True)
            repository.write_json(output / 'lead/artifacts/result.json', {'text': 'report'})
            (output / 'report.md').mkdir()
            deployment = mock.Mock(output=output, closed=True)
            deployment.run.return_value = {'status': 'passed'}
            with mock.patch.object(broker, 'Deployment', return_value=deployment), self.assertRaises(IsADirectoryError):
                broker.run_demo(output, 'team', 'broker', fixture=True)
            self.assertEqual(json.loads((output / 'validation.json').read_text())['status'], 'failed')

    def test_workload_mounts_are_scoped_and_output_collision_preserved(self):
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / 'run'
            with mock.patch.object(broker, 'certificates'), mock.patch.object(broker.subprocess, 'run', return_value=mock.Mock(stdout='image')):
                deployment = broker.Deployment(output, 'team', 'broker', '', fixture=True)
            self.addCleanup(lambda: __import__('shutil').rmtree(deployment.staging, ignore_errors=True))
            config = json.loads((deployment.staging / 'compose.json').read_text())
            for role, peer in (('lead', 'worker'), ('worker', 'lead')):
                mounts = ' '.join(config['services'][role]['volumes'])
                self.assertIn(role + '.key', mounts)
                self.assertNotIn(peer + '.key', mounts)
                self.assertNotIn('ca.key', mounts)
                self.assertNotIn('/data', mounts)
            self.assertNotIn('ports', config['services']['broker'])
            self.assertNotIn('environment', config['services']['broker'])
            with self.assertRaises(FileExistsError):
                broker.Deployment(output, 'team', 'broker', '', fixture=True)
            self.assertTrue((output / 'run.json').exists())


@unittest.skipUnless(os.environ.get('ZENLOOP_DOCKER_TESTS') == '1', 'set ZENLOOP_DOCKER_TESTS=1')
class RealDeploymentTests(unittest.TestCase):
    def test_two_agents_exchange_findings_over_real_broker(self):
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / 'run'
            result = broker.run_demo(output, 'zenloop-team:demo', 'zlc-broker:demo', fixture=True)
            self.assertEqual(result['status'], 'passed')
            self.assertEqual(result['cleanup'], 'passed')
            self.assertIn('Available(2, 5) = 0', (output / 'report.md').read_text())
            config = json.loads((output / 'run.json').read_text())
            self.assertFalse(Path(config['private_staging']).exists())
