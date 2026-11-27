import importlib.util
import json
from pathlib import Path
import tempfile
import subprocess
import sys
import unittest

spec = importlib.util.spec_from_file_location('discovery_run', Path(__file__).with_name('run.py'))
run = importlib.util.module_from_spec(spec)
spec.loader.exec_module(run)


class ControllerTests(unittest.TestCase):
    def test_schedule_contains_every_cell_without_replacement(self):
        jobs = run.schedule(5, 42)
        self.assertEqual(len(jobs), 240)
        self.assertEqual(jobs, run.schedule(5, 42))
        self.assertEqual(len({tuple(sorted(j.items())) for j in jobs}), 240)
        for i in range(0, len(jobs), 4):
            self.assertEqual({(j['variant'], j['cache']) for j in jobs[i:i+4]},
                             {('inline', True), ('inline', False), ('describe', True), ('describe', False)})

    def test_pricing_rejects_nonfinite_negative_and_missing(self):
        pricing = dict(model='pinned', currency='USD', date='2026-11-15', service_tier='standard',
                       **{k: 1 for k in run.RATE_KEYS})
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory)/'prices.json'
            path.write_text(json.dumps(pricing))
            self.assertEqual(run.load_pricing(path), pricing)
            for bad in (-1, float('nan'), True, None):
                path.write_text(json.dumps(dict(pricing, output_per_million=bad)))
                with self.assertRaises(ValueError):
                    run.load_pricing(path)

    def test_failures_remain_in_cost_per_success(self):
        job = dict(variant='inline', cache=True)
        trials = [dict(job=job, events=[dict(kind='request', cost_usd=2),
                   dict(kind='task', turn=1, success=True, elapsed_seconds=3)]),
                  dict(job=job, events=[dict(kind='request', cost_usd=4),
                   dict(kind='task', turn=1, success=False, elapsed_seconds=7)])]
        result = run.summarize(trials)['inline/cache=True']
        self.assertEqual(result['spend_usd'], 6)
        self.assertEqual(result['cost_per_success_usd'], 6)
        self.assertEqual(result['checkpoints'][1]['median_elapsed_seconds'], 5)
        self.assertEqual(result['checkpoints'][6]['complete_sessions'], 0)
        self.assertIsNone(run.summarize([trials[1]])['inline/cache=True']['cost_per_success_usd'])

    def test_paired_analysis_preserves_unknown_cache_usage(self):
        trials = []
        for variant, cost, elapsed in [('inline', 5, 3), ('describe', 2, 8)]:
            job = dict(repeat=0, matches=1, complex=False, workflow='one', cache=True, variant=variant)
            trials.append(dict(job=job, events=[dict(kind='request', turn=1, cost_usd=cost,
                usage=dict(input_tokens=20, output_tokens=2)),
                dict(kind='task', turn=1, success=True, elapsed_seconds=elapsed)]))
        rows = run.paired_analysis(trials)
        row = next(r for r in rows if r['cache'] and r['matches']==1 and not r['complex']
                   and r['workflow']=='one' and r['checkpoint']==1)
        metrics = row['differences_inline_minus_describe']
        self.assertEqual(metrics['cost_usd']['mean'], 3)
        self.assertEqual(metrics['elapsed_seconds']['mean'], -5)
        self.assertNotIn('cached_input_tokens', metrics)
        self.assertIsNone(metrics['cost_usd']['bootstrap_95_percent'])

    def test_controller_freezes_prices_and_stops_at_budget(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            pricing = root/'source.json'
            pricing.write_text(json.dumps(dict(model='pinned', currency='USD', date='2026-11-15',
                service_tier='standard', **{k: 1 for k in run.RATE_KEYS})))
            worker = root/'worker'
            worker.write_text('#!/usr/bin/env python3\n' + """import json, os, pathlib, sys
assert os.environ['ZENLOOP_LIVE_TESTS']=='1'
p = pathlib.Path(sys.argv[sys.argv.index('--pricing')+1])
assert p.name=='pricing.json'
assert p.parent.name=='output'
print(json.dumps(dict(kind='request', turn=1, cost_usd=1, cost_status='estimated', usage={})))
for turn in range(1,7):
    print(json.dumps(dict(kind='task', turn=turn, success=True, elapsed_seconds=1)))
print(json.dumps(dict(kind='result', success=True)))
""")
            worker.chmod(0o700)
            preview = subprocess.run([sys.executable, str(Path(run.__file__)), '--worker', str(worker),
                '--pricing', str(pricing), '--budget-usd', '1', '--repeats', '1', '--quick',
                '--output', str(root/'preview'), '--dry-run'], capture_output=True, text=True, check=True)
            preview_data = json.loads(preview.stdout)
            self.assertEqual(preview_data['sessions'], 4)
            self.assertEqual(preview_data['tasks'], 24)
            self.assertTrue(all(j['matches']==8 and j['complex'] and j['workflow']=='dependent'
                                for j in preview_data['jobs']))

            subprocess.run([sys.executable, str(Path(run.__file__)), '--worker', str(worker),
                '--pricing', str(pricing), '--budget-usd', '1', '--repeats', '1',
                '--output', str(root/'output'), '--live'], check=True)
            summary = json.loads((root/'output'/'summary.json').read_text())
            self.assertEqual(summary['completed_sessions'], 1)
            self.assertEqual(summary['spent_usd'], 1)
            self.assertEqual(json.loads((root/'output'/'pricing.json').read_text()), json.loads(pricing.read_text()))
            worker.write_text('#!/usr/bin/env python3\nimport json\nprint(json.dumps(dict(kind="admission", reserved_usd=0.75)))\nprint("malformed")\n')
            failed = subprocess.run([sys.executable, str(Path(run.__file__)), '--worker', str(worker),
                '--pricing', str(pricing), '--budget-usd', '1', '--repeats', '1',
                '--output', str(root/'interrupted'), '--live'], capture_output=True)
            self.assertNotEqual(failed.returncode, 0)
            summary = json.loads((root/'interrupted'/'summary.json').read_text())
            self.assertEqual(summary['spent_usd'], 0.75)
            self.assertEqual(summary['attempted_sessions'], 1)
            self.assertEqual(summary['completed_sessions'], 0)
            self.assertEqual(summary['groups']['inline/cache=True']['cost_statuses'], {'reserved_unknown': 1})
            worker.write_text('#!/usr/bin/env python3\nimport json\nprint(json.dumps(dict(kind="admission", reserved_usd=0.75)))\nprint(json.dumps(dict(kind="request", cost_usd=None)))\n')
            failed = subprocess.run([sys.executable, str(Path(run.__file__)), '--worker', str(worker),
                '--pricing', str(pricing), '--budget-usd', '1', '--repeats', '1',
                '--output', str(root/'invalidcost'), '--live'], capture_output=True)
            self.assertNotEqual(failed.returncode, 0)
            self.assertEqual(json.loads((root/'invalidcost'/'summary.json').read_text())['spent_usd'], 0.75)



    def test_priced_refusal_can_continue_but_uncertain_accounting_cannot(self):
        trial = dict(exit_code=0, events=[dict(kind='task', error='model refused the request'),
            dict(kind='result', accounting_complete=True)])
        self.assertTrue(run.can_continue(trial))
        trial['events'].append(dict(kind='request', cost_status='reserved_unknown'))
        self.assertFalse(run.can_continue(trial))
        trial['events'] = [dict(kind='task', error='model-call limit exhausted'), dict(kind='result', accounting_complete=True)]
        self.assertTrue(run.can_continue(trial))
        trial['events'] = [dict(kind='task', error='budget admission denied'), dict(kind='result')]
        self.assertFalse(run.can_continue(trial))

    def test_production_alternative_is_identified_and_not_mixed(self):
        trials=[]
        for variant,cost in [('inline',3),('load',1)]:
            trials.append(dict(job=dict(repeat=0,matches=1,complex=False,workflow='one',cache=True,variant=variant),
                events=[dict(kind='request',turn=1,cost_usd=cost),dict(kind='task',turn=1,success=True,elapsed_seconds=1)]))
        row=next(r for r in run.paired_analysis(trials) if r['cache'] and r['matches']==1
                 and not r['complex'] and r['workflow']=='one' and r['checkpoint']==1)
        self.assertEqual(row['alternative'],'load')
        self.assertEqual(row['differences_inline_minus_load']['cost_usd']['mean'],2)
        mixed=dict(trials[1],job=dict(trials[1]['job'],variant='describe'))
        with self.assertRaises(ValueError):run.paired_analysis(trials+[mixed])


if __name__ == '__main__':
    unittest.main()
