#!/usr/bin/env python3
"""Aggregate valid measurements without dropping failed trials."""
import argparse
import json
import statistics
from pathlib import Path


def summarize(rows):
    groups = {}
    for row in rows:
        key = tuple(row.get(k) for k in ['fixture','kind','mode','pages','agents','execution','idle','limit','strategy'])
        group = groups.setdefault(key,dict(zip(['fixture','kind','mode','pages','agents','execution','idle','limit','strategy'],key)))
        group.setdefault('trials',[]).append(row)
    output = []
    for group in groups.values():
        trials = group.pop('trials')
        group['valid_trials'] = sum(t['valid'] for t in trials)
        group['failed_trials'] = len(trials)-group['valid_trials']
        metrics = {}
        for row in trials:
            if not row['valid']:
                continue
            r = row['result']
            values = dict(wall_seconds=r['elapsed_seconds'],cpu_seconds=r['paused']['cpu_seconds']-r['before']['cpu_seconds'],allocated_bytes=r['paused']['total_alloc']-r['before']['total_alloc'],peak_rss_bytes=max([v['high_water_rss_bytes'] for v in [r['before'],r['paused'],r['after_idle'],r['after_close'],r['after_gc']]]+[s['rss'] for s in row.get('samples',[])]),http_bytes=sum(a['http_bytes'] for a in r['results']),cursor_bytes=sum(a['cursor_bytes'] for a in r['results']),first_page_seconds=statistics.mean(a['first_page_seconds'] for a in r['results']),idle_cpu_seconds=r['after_idle']['cpu_seconds']-(r.get('paused_after_gc') or r['paused'])['cpu_seconds'])
            for key,value in (r['results'][0]['stats'] or {}).items():
                if isinstance(value,(float,int)):
                    values['engine_'+key]=sum(a['stats'][key] for a in r['results'])
            if r.get('paused_after_gc'):
                values['paused_live_heap_bytes']=r['paused_after_gc']['heap_alloc']
            for key,value in values.items():
                metrics.setdefault(key,[]).append(value)
        group['metrics']={k:dict(median=statistics.median(v),minimum=min(v),maximum=max(v)) for k,v in metrics.items()}
        output.append(group)
    return output

if __name__ == '__main__':
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('results',type=Path)
    p.add_argument('--output',type=Path,required=True)
    a=p.parse_args()
    a.output.write_text(json.dumps(summarize(json.loads(a.results.read_text())),indent=2)+'\n')
