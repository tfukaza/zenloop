#!/usr/bin/env python3
"""Compare isolated pagination prototypes with externally prepared fixtures."""
import argparse
import hashlib
import json
import platform
import math
import sys
import os
import subprocess
import threading
import psutil
from pathlib import Path


def fixtures(root):
    root.mkdir(parents=True)
    many = root / 'many'
    many.mkdir()
    for i in range(1000):
        (many / f'{i:04}.txt').write_text('ordinary source line\n' * 50 + 'hit\n')
    dense = root / 'dense'
    dense.write_text('hit\n' * 1000 + 'ordinary source line\n' * 10000)
    sparse = root / 'sparse'
    sparse.mkdir()
    for i in range(32):
        (sparse / f'{i:04}.txt').write_text('ordinary source line\n' * 10000 + ('hit\n' if i == 31 else ''))
    long = root / 'long'
    long.write_text('hit\n' + 'x' * (900 * 1024))
    wide = root / 'wide'
    wide.mkdir()
    for i in range(10000):
        (wide / f'{i:05}').touch()
    nested = root / 'nested'
    nested.mkdir()
    for i in range(10):
        sub = nested / f'{i:02}'
        for depth in range(8):
            sub = sub / 'a'
            sub.mkdir(parents=True, exist_ok=True)
            for j in range(13):
                (sub / f'{j:02}.txt').write_text('hit\n')
    read = root / 'read'
    read.write_text('ordinary source line\n' * 10000)
    return root


def matrix(root, quick, defaults=False, production=False):
    if production:
        cases=[]
        for kind,mode in [('search','content'),('search','files'),('search','count'),('glob','')]:
            for limit in ([1000] if kind=='glob' else [10,200]):
                for pages in [1,0]:
                    cases.append(dict(fixture='wide' if kind=='glob' else 'many',kind=kind,mode=mode,limit=limit,pages=pages,agents=1,execution='direct',strategies=['position','production']))
        for execution in ['sdk','http']:
            for agents in [1,4]:
                for limit in [10,200]:
                    cases.append(dict(fixture='many',kind='search',mode='content',limit=limit,pages=0,agents=agents,execution=execution,strategies=['position','production']))
        for execution,agents,pages in [('direct',1,1),('direct',1,0),('sdk',1,0),('sdk',4,0),('http',1,0),('http',4,0)]:
            cases.append(dict(fixture='read',kind='read',mode='',limit=2000,pages=pages,agents=agents,execution=execution,strategies=['production-lines','production']))
        return cases
    if defaults:
        cases=[]
        for fixture,kind,mode,limit in [("many","search","content",200),("many","search","files",200),("many","search","count",200),("wide","glob","",1000),("read","read","",2000)]:
            for pages in [1,2,0]:
                cases.append(dict(fixture=fixture,kind=kind,mode=mode,limit=limit,pages=pages,agents=1,execution="direct"))
        for execution in ["sdk","http"]:
            for agents in [1,4]:
                cases.append(dict(fixture="many",kind="search",mode="content",limit=200,pages=0,agents=agents,execution=execution))
        return cases
    cases = []
    for fixture, kind, mode in [('many','search','content'),('many','search','files'),('many','search','count'),('dense','search','content'),('sparse','search','content'),('long','search','content'),('wide','glob',''),('nested','glob',''),('read','read','')]:
        for pages in ([2] if quick else [1, 2, 100, 0]):
            cases.append(dict(fixture=fixture, kind=kind, mode=mode, pages=pages, agents=1, execution='direct'))
    for execution in ['sdk', 'http']:
        for agents in [1,4]:
            for pages in ([2] if quick else [2,100]):
                cases.append(dict(fixture='many',kind='search',mode='content',pages=pages,agents=agents,execution=execution))
    for agents in ([1] if quick else [1,4,16]):
        cases.append(dict(fixture='wide',kind='glob',mode='',pages=1,agents=agents,execution='direct',idle=True))
    return cases


def expected_digest(case):
    fixture,kind,mode = case['fixture'],case['kind'],case['mode']
    entries=[]
    if fixture == 'many':
        for i in range(1000):
            v=dict(path=f'{i:04}.txt')
            if mode=='content': v.update(line=51,text='hit')
            if mode=='count': v.update(count=1)
            entries.append(v)
    elif fixture in ['dense','sparse','long']:
        if fixture=='dense': entries=[dict(path=case['path'],line=i+1,text='hit') for i in range(1000)]
        elif fixture=='sparse': entries=[dict(path='0031.txt',line=10001,text='hit')]
        else: entries=[dict(path=case['path'],line=1,text='hit')]
    elif fixture=='read':
        entries=[dict(path=case['path'],line=i+1,text='ordinary source line') for i in range(10000)]
    elif fixture=='wide':
        entries=[dict(path=f'{i:05}') for i in range(10000)]
    else:
        # Each directory visits numbered files before its child directory a.
        for branch in range(10):
            for depth in range(1,9):
                for j in range(13):
                    entries.append(dict(path=f'{branch:02}/'+'a/'*depth+f'{j:02}.txt'))
    if case['pages']: entries=entries[:case['pages']*case.get('limit',10)]
    h=hashlib.sha256()
    for entry in entries:
        h.update(json.dumps(entry,separators=(',',':'),ensure_ascii=False).encode()+b'\n')
    return h.hexdigest()


def validate(case, result):
    try:
        _validate(case,result)
    except (KeyError,TypeError,IndexError,AttributeError) as exc:
        raise ValueError('malformed worker result') from exc

def _validate(case,result):
    if result.get('valid') is not True or result.get('driver') != case['execution']:
        raise ValueError('unexpected worker identity or validity')
    totals = dict(many=1000,dense=1000,sparse=1,long=1,wide=10000,nested=1040,read=10000)
    want = totals[case['fixture']]
    if case['pages']:
        want = min(want,case['pages']*case.get('limit',10))
    if len(result['results']) != case['agents']:
        raise ValueError('wrong agent count')
    for agent in result['results']:
        if result.get('strategy') in ['production','production-lines']:
            if agent['stats'] is not None or agent['after_close'] is not None:
                raise ValueError('production I/O counters must be unknown')
        elif agent['after_close']['ActiveCursors'] != 0 or agent['after_close']['OpenFiles'] != 0:
            raise ValueError('cursor or descriptor leaked after cleanup')
        if agent['digest'] != expected_digest(case):
            raise ValueError('incorrect entry contents/order')
        if agent['pages'] != math.ceil(want/case.get('limit',10)):
            raise ValueError('wrong page count')
        if agent['entries'] != want:
            raise ValueError(f"wrong entry count {agent['entries']} expected {want}")
        if case['execution'] != 'direct' and agent['model_calls'] != agent['pages']+1:
            raise ValueError('wrong model/tool count')
        if agent['http_requests'] != (agent['pages']+1 if case['execution']=='http' else 0):
            raise ValueError('wrong HTTP count')


def audit_digests(rows):
    groups = {}
    for row in rows:
        if not row['valid']:
            continue
        key = tuple(row.get(k) for k in ['fixture','kind','mode','pages','agents','execution','idle','limit'])
        hashes = {agent['digest'] for agent in row['result']['results']}
        if len(hashes) != 1 or key in groups and hashes != groups[key]:
            row.update(valid=False,error='result digest differs between agents/strategies')
        groups.setdefault(key,hashes)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--worker', type=Path, required=True)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--repeats', type=int, default=5)
    parser.add_argument('--quick', action='store_true')
    parser.add_argument('--defaults', action='store_true')
    parser.add_argument('--production', action='store_true')
    args = parser.parse_args()
    if args.repeats < 1:
        parser.error('repeats must be positive')
    args.output.mkdir(parents=True, exist_ok=False)
    root = fixtures(args.output / 'fixtures').resolve()
    worker = args.worker.resolve()
    source_files = sorted(p for base in ['sdk','internal','experiments/pagination'] for p in Path(base).rglob('*') if p.suffix in ['.go','.py'])
    source_files += [Path(name) for name in ['go.mod', 'go.sum', 'sdk/go.mod', 'sdk/go.sum']]
    source_hash = hashlib.sha256()
    for source in source_files:
        source_hash.update(str(source).encode()+b'\0'+source.read_bytes())
    manifest = dict(source_sha256=source_hash.hexdigest(), python=sys.version, psutil=psutil.__version__, runtime_environment={k:os.environ.get(k) for k in ['GOGC','GOMEMLIMIT','GOMAXPROCS','GOFLAGS']}, source_branch='codex/memory-pagination@dc2902f (reference only)', platform=platform.platform(),worker=str(worker),sha256=hashlib.sha256(worker.read_bytes()).hexdigest(),build=subprocess.check_output(['go','version','-m',str(worker)],text=True),repeats=args.repeats)
    (args.output / 'manifest.json').write_text(json.dumps(manifest,indent=2))
    rows = []
    for repeat in range(args.repeats):
        for case in matrix(root,args.quick,args.defaults,args.production):
            case['path'] = str(root/case['fixture'])
            order = case.get('strategies',['rescan','position','live'])
            order = order[repeat % len(order):] + order[:repeat % len(order)]
            for strategy in order:
                row = dict(case, strategy=strategy, repeat=repeat)
                command = [str(worker),'--strategy',strategy,'--path',str(root/case['fixture']),'--kind',case['kind'],'--mode',case['mode'],'--pages',str(case['pages']),'--agents',str(case['agents']),'--driver',case['execution'],'--limit',str(case.get('limit',10)),'--max-bytes',str(1048576 if case['kind']=='read' and (args.defaults or args.production) else 65536)]
                if case['kind'] == 'glob':
                    command += ['--pattern','**/*']
                if case.get('idle'):
                    command += ['--idle','1s']
                try:
                    process = subprocess.Popen(command,stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True)
                    stop = threading.Event()
                    samples, observer_errors = [], []
                    def monitor():
                        try:
                            observed = psutil.Process(process.pid)
                            identity = observed.create_time()
                        except psutil.NoSuchProcess:
                            return
                        except Exception as exc:
                            observer_errors.append(str(exc))
                            return
                        while not stop.is_set():
                            try:
                                if observed.create_time() != identity or observed.children(recursive=True):
                                    raise RuntimeError('PID changed or unexpected child process')
                                item = dict(rss=observed.memory_info().rss, fds=observed.num_fds())
                                try:
                                    item['io'] = observed.io_counters()._asdict()
                                except (AttributeError,NotImplementedError,psutil.AccessDenied):
                                    item['io'] = None
                                samples.append(item)
                            except psutil.NoSuchProcess:
                                break
                            except Exception as exc:
                                observer_errors.append(str(exc))
                                break
                            stop.wait(.002)
                    thread = threading.Thread(target=monitor)
                    thread.start()
                    try:
                        stdout, stderr = process.communicate(timeout=180)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        stdout, stderr = process.communicate()
                        row.update(stdout=stdout,stderr=stderr)
                        raise
                    finally:
                        stop.set()
                        thread.join()
                    row.update(stdout=stdout,stderr=stderr,exit_code=process.returncode,samples=samples,observer_errors=observer_errors)
                    if observer_errors:
                        raise ValueError(str(observer_errors))
                    row['result'] = json.loads(stdout)
                    validate(case,row['result'])
                    if row['result'].get('strategy') != strategy:
                        raise ValueError('wrong strategy')
                    row['valid'] = process.returncode == 0 and row['result']['valid']
                except (subprocess.TimeoutExpired,json.JSONDecodeError,OSError,ValueError) as exc:
                    row.update(valid=False,error=str(exc))
                rows.append(row)
                (args.output/f'trial-{len(rows):04}.json').write_text(json.dumps(row,indent=2))
                print(f"{len(rows)} {strategy} {case['fixture']} {case['execution']} pages={case['pages']} valid={row['valid']}",flush=True)
    audit_digests(rows)
    for i,row in enumerate(rows,1):
        (args.output/f'trial-{i:04}.json').write_text(json.dumps(row,indent=2))
    (args.output/'results.json').write_text(json.dumps(rows,indent=2))
    if not all(row['valid'] for row in rows):
        raise SystemExit('Some trials failed; raw evidence retained')

if __name__ == '__main__':
    main()
