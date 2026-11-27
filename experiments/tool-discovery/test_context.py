import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
import subprocess
import sys
import unittest


def module(name, file):
    spec = importlib.util.spec_from_file_location(name, Path(__file__).with_name(file))
    result = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(result)
    return result


run = module('sweep_run', 'run.py')
prepare = module('prepare_context', 'prepare_context.py')


class ContextTests(unittest.TestCase):
    def test_calibration_uses_realistic_complete_records(self):
        calls = []
        def count(text):
            calls.append(text)
            return len(text.split())
        text, tokens = prepare.calibrate(8000, prepare.records(), count)
        self.assertGreaterEqual(tokens, 7760)
        self.assertLessEqual(tokens, 8000)
        self.assertTrue(text.endswith('requested product.\n'))
        self.assertLess(len(calls), 15)
        self.assertIn('notebook', text)

    def test_context_hash_and_model_validation(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            data = b'Fictional notebook catalog.'
            (root/'reference.txt').write_bytes(data)
            manifest = root/'contexts.json'
            manifest.write_text(json.dumps(dict(model='pinned', contexts=[dict(target_tokens=8000,
                actual_tokens=7990, filename='reference.txt', sha256=hashlib.sha256(data).hexdigest())])))
            self.assertEqual(run.load_contexts(manifest, 'pinned')[8000]['data'], data)
            with self.assertRaises(ValueError):
                run.load_contexts(manifest, 'different')
            (root/'reference.txt').write_text('changed')
            with self.assertRaises(ValueError):
                run.load_contexts(manifest, 'pinned')

    def test_pairing_never_mixes_sizes_or_incomplete_arms(self):
        trials = []
        for size, costs in [(8000, (3, 1)), (32000, (5, 4)), (128000, (9,))]:
            for variant, cost in zip(('inline', 'describe'), costs):
                job = dict(repeat=0, matches=8, complex=True, workflow='dependent', cache=True,
                           variant=variant, context_tokens=size)
                trials.append(dict(job=job, events=[dict(kind='request', turn=1, cost_usd=cost),
                    dict(kind='task', turn=1, success=True, elapsed_seconds=1)]))
        summary = run.summarize(trials)
        self.assertEqual(summary['inline/cache=True/context=8000']['spend_usd'], 3)
        rows = [r for r in run.paired_analysis(trials) if r['cache'] and r['matches']==8
                and r['complex'] and r['workflow']=='dependent' and r['checkpoint']==1]
        rows = {r['context_tokens']:r for r in rows}
        self.assertEqual(rows[8000]['differences_inline_minus_describe']['cost_usd']['mean'], 2)
        self.assertEqual(rows[32000]['differences_inline_minus_describe']['cost_usd']['mean'], 1)
        self.assertEqual(rows[128000]['eligible_complete_pairs'], 0)
        self.assertEqual(rows[128000]['observed_session_pairs'], 1)

    def test_subprocess_uses_frozen_context_after_source_changes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            data = b'Fictional notebook reference.'
            source = root/'reference.txt'
            source.write_bytes(data)
            manifest = root/'contexts.json'
            manifest.write_text(json.dumps(dict(model='pinned', contexts=[dict(target_tokens=8000,
                actual_tokens=7990, filename='reference.txt', sha256=hashlib.sha256(data).hexdigest())])))
            prices = root/'prices.json'
            prices.write_text(json.dumps(dict(model='pinned', currency='USD', date='2026-11-15',
                service_tier='standard', **{k:1 for k in run.RATE_KEYS})))
            worker = root/'worker'
            worker.write_text('#!/usr/bin/env python3\n'+"""import json, pathlib, sys
frozen=pathlib.Path(sys.argv[sys.argv.index('--context-file')+1])
assert frozen.parent.name=='contexts'
(frozen.parent.parent.parent/'reference.txt').write_text('changed source')
assert frozen.read_bytes()==b'Fictional notebook reference.'
print(json.dumps(dict(kind='request',turn=1,cost_usd=1,cost_status='estimated')))
for turn in range(1,7):
 print(json.dumps(dict(kind='task',turn=turn,success=True,elapsed_seconds=1)))
print(json.dumps(dict(kind='result',accounting_complete=True)))
""")
            worker.chmod(0o700)
            command=[sys.executable,str(Path(run.__file__)), '--worker',str(worker),
                '--pricing',str(prices),'--output',str(root/'output'),'--context-manifest',str(manifest),
                '--quick','--repeats','1','--budget-usd','1','--live']
            subprocess.run(command,check=True)
            self.assertEqual(source.read_text(),'changed source')
            self.assertEqual((root/'output'/'contexts'/'8000.txt').read_bytes(),data)
            resumed=subprocess.run(command+['--resume'],capture_output=True)
            self.assertNotEqual(resumed.returncode,0)
            self.assertEqual(json.loads((root/'output'/'summary.json').read_text())['spent_usd'],1)

    def test_control_pairs_do_not_replace_original_pairs(self):
        trials=[]
        for simple, costs in [(False,(2,1)),(True,(8,3))]:
            for variant,cost in zip(('inline','describe'),costs):
                job=dict(repeat=0,matches=8,complex=True,workflow='dependent',cache=True,
                         variant=variant,context_tokens=8000,simple_arguments=simple)
                trials.append(dict(job=job,events=[dict(kind='request',turn=1,cost_usd=cost),
                    dict(kind='task',turn=1,success=True,elapsed_seconds=1)]))
        rows=[r for r in run.paired_analysis(trials) if r['context_tokens']==8000 and r['cache']
              and r['matches']==8 and r['complex'] and r['workflow']=='dependent' and r['checkpoint']==1]
        self.assertEqual({r['simple_arguments']:r['differences_inline_minus_describe']['cost_usd']['mean']
                          for r in rows},{False:1,True:5})
        groups=run.summarize(trials)
        self.assertEqual(groups['inline/cache=True/context=8000/simple_arguments=True']['spend_usd'],8)
        self.assertEqual(groups['inline/cache=True/context=8000']['spend_usd'],2)


if __name__ == '__main__':
    unittest.main()
