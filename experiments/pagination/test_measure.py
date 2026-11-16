import copy
import hashlib
import json
import tempfile
import unittest
from pathlib import Path
import measure
import summarize


class MatrixTests(unittest.TestCase):
    def test_comparison_has_full_journeys_and_idle_pressure(self):
        rows = measure.matrix(Path('/fixture'), False)
        for name in ['many','dense','sparse','long','wide','nested','read']:
            self.assertEqual({r['pages'] for r in rows if r['fixture'] == name and not r.get('idle') and r['execution'] == 'direct'}, {0,1,2,100})
        self.assertEqual({r['agents'] for r in rows if r.get('idle')}, {1,4,16})
        for execution in ['sdk','http']:
            self.assertEqual({(r['agents'],r['pages']) for r in rows if r['execution']==execution}, {(1,2),(1,100),(4,2),(4,100)})

    def test_production_matrix_uses_native_read_pages(self):
        rows=measure.matrix(Path('/fixture'),False,production=True)
        self.assertEqual(len(rows),28)
        for row in rows:
            if row['kind']=='read':
                self.assertEqual(row['limit'],2000)
                self.assertEqual(row['strategies'],['production-lines','production'])
            else:
                self.assertEqual(row['strategies'],['position','production'])

    def test_fixture_contents_have_independent_expected_results(self):
        with tempfile.TemporaryDirectory() as parent:
            root = measure.fixtures(Path(parent)/'fixtures')
            self.assertEqual(len(list((root/'many').iterdir())),1000)
            self.assertEqual((root/'many'/'0000.txt').read_text().splitlines()[50], 'hit')
            self.assertEqual((root/'dense').read_text().splitlines().count('hit'),1000)
            self.assertEqual(len(list((root/'nested').rglob('*.txt'))),1040)
            self.assertEqual(len(list((root/'wide').iterdir())),10000)
            self.assertEqual(len((root/'read').read_text().splitlines()),10000)


class ValidationTests(unittest.TestCase):
    def case_and_result(self, execution='http'):
        case = dict(fixture='many', kind='search', mode='content', pages=2,
                    agents=1, execution=execution, path='/fixture/many')
        agent = dict(after_close=dict(ActiveCursors=0,OpenFiles=0), entries=20, pages=2, digest=measure.expected_digest(case),
                     model_calls=3 if execution != 'direct' else 0,
                     http_requests=3 if execution == 'http' else 0)
        return case, dict(valid=True, driver=execution, results=[agent])

    def test_correct_fixture_result_is_accepted(self):
        for execution in ['direct', 'sdk', 'http']:
            with self.subTest(execution=execution):
                case, result = self.case_and_result(execution)
                measure.validate(case, result)

    def test_unobserved_production_io_is_explicitly_unknown(self):
        case,result=self.case_and_result()
        result['strategy']='production'
        agent=result['results'][0]
        agent.update(stats=None,after_close=None)
        measure.validate(case,result)
        agent['stats']={}
        with self.assertRaises(ValueError):measure.validate(case,result)
        agent['stats']=None
        result['strategy']='position'
        with self.assertRaises(ValueError):measure.validate(case,result)

    def test_wrong_entries_pages_calls_and_digest_are_rejected(self):
        case, result = self.case_and_result()
        for field, value in [('entries', 19), ('pages', 1), ('model_calls', 4),
                             ('http_requests', 2), ('digest', '0' * 64), ('after_close', dict(ActiveCursors=1,OpenFiles=0))]:
            with self.subTest(field=field):
                wrong = copy.deepcopy(result)
                wrong['results'][0][field] = value
                with self.assertRaises(ValueError):
                    measure.validate(case, wrong)

    def test_worker_identity_and_agent_count_are_checked(self):
        case, result = self.case_and_result()
        for wrong in [dict(result, valid=False), dict(result, driver='sdk'),
                      dict(result, results=[]),
                      dict(result, results=result['results'] * 2)]:
            with self.subTest(result=wrong):
                with self.assertRaises(ValueError):
                    measure.validate(case, wrong)

    def test_malformed_results_become_validation_errors(self):
        case, result = self.case_and_result()
        for wrong in [None, [], {}, dict(result, results=None),
                      dict(result, results=[{}]), dict(result, results=[None])]:
            with self.subTest(result=wrong):
                with self.assertRaises(ValueError):
                    measure.validate(case, wrong)

    def test_expected_digest_has_independent_order_and_content(self):
        cases = [
            (dict(fixture='many', kind='search', mode='content', pages=1),
             [dict(path=f'{i:04}.txt', line=51, text='hit') for i in range(10)]),
            (dict(fixture='many', kind='search', mode='count', pages=1),
             [dict(path=f'{i:04}.txt', count=1) for i in range(10)]),
            (dict(fixture='read', kind='read', mode='', pages=1, path='/f/read'),
             [dict(path='/f/read', line=i, text='ordinary source line')
              for i in range(1, 11)]),
            (dict(fixture='nested', kind='glob', mode='', pages=2),
             [dict(path=f'00/a/{i:02}.txt') for i in range(13)] +
             [dict(path=f'00/a/a/{i:02}.txt') for i in range(7)]),
        ]
        for case, entries in cases:
            with self.subTest(fixture=case['fixture'], mode=case['mode']):
                expected = hashlib.sha256(b''.join(
                    json.dumps(entry, ensure_ascii=False, separators=(',', ':')).encode() + b'\n'
                    for entry in entries)).hexdigest()
                self.assertEqual(measure.expected_digest(case), expected)

    def test_disagreement_and_failed_trials_are_preserved(self):
        case, result = self.case_and_result()
        good = dict(case, strategy='rescan', valid=True, result=result)
        bad = copy.deepcopy(good)
        bad['strategy'] = 'position'
        bad['result']['results'][0]['digest'] = '0' * 64
        rows = [good, bad]
        measure.audit_digests(rows)
        self.assertTrue(rows[0]['valid'])
        self.assertFalse(rows[1]['valid'])
        failed = summarize.summarize([rows[1]])
        self.assertEqual(len(failed), 1)
        self.assertEqual(failed[0]['failed_trials'], 1)
        self.assertEqual(failed[0]['valid_trials'], 0)
        self.assertEqual(failed[0]['metrics'], {})

if __name__ == '__main__':
    unittest.main()
