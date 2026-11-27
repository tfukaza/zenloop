"""Calibrate deterministic fictional shopping references with the token-count API."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import urllib.request


def records():
    colors = ('blue', 'green', 'red', 'yellow', 'purple', 'orange', 'white')
    items = ('notebook', 'pencil case', 'writing pad', 'desk organizer', 'bookmark', 'folder')
    return [f'Reference listing REF-{i:05d}: {colors[i % len(colors)]} {items[i % len(items)]}. '
            f'This fictional stationery listing has {40+i%120} pages or compartments and a comparison '
            f'price of {2+i%17}.{i%100:02d} demo credits. Packaging uses a paper sleeve. '
            'The display photograph would show the item beside a ruler on a plain desk. '
            'Suggested uses include writing notes, organizing school supplies, and comparing gift ideas. '
            'Delivery estimates in this reference are illustrative only. This is background catalog '
            'material, not a tool definition or a lookup result for the requested product.\n'
            for i in range(3000)]


def calibrate(target, rows, count):
    header = ('Fictional stationery store reference catalog. Reference listing IDs are distinct '
              'from task product IDs. Use the actual lookup tools for requested product receipts.\n')
    low, high = 0, len(rows)
    memo = {}
    def measure(n):
        if n not in memo:
            memo[n] = count(header + ''.join(rows[:n]))
        return memo[n]
    if measure(high) < target:
        raise ValueError('reference corpus too short')
    while low < high:
        mid = (low+high+1)//2
        if measure(mid) <= target:
            low = mid
        else:
            high = mid-1
    if low == 0 or measure(low) < target*.97:
        raise ValueError('could not calibrate within 3 percent')
    return header+''.join(rows[:low]), measure(low)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--model', default='claude-sonnet-4-5-20250929')
    parser.add_argument('--sizes', default='8000,32000,128000')
    args = parser.parse_args()
    key = os.environ['ANTHROPIC_API_KEY']
    args.output.mkdir(parents=True, exist_ok=False)
    def count(text):
        data = json.dumps(dict(model=args.model, system=text,
            messages=[dict(role='user', content='Acknowledge the reference catalog.')])).encode()
        request = urllib.request.Request('https://api.anthropic.com/v1/messages/count_tokens', data=data,
            headers={'x-api-key':key, 'anthropic-version':'2023-06-01', 'content-type':'application/json'})
        with urllib.request.urlopen(request, timeout=60) as response:
            result = json.load(response)
        tokens = result['input_tokens']
        if not isinstance(tokens,int) or tokens <= 0:
            raise ValueError('invalid token count')
        return tokens
    contexts = []
    for target in map(int,args.sizes.split(',')):
        if target < 1000 or target > 128000:
            raise ValueError('context targets must be within 1000..128000')
        text, actual = calibrate(target, records(), count)
        data=text.encode()
        name=f'{target}.txt'
        (args.output/name).write_bytes(data)
        entry=dict(target_tokens=target, actual_tokens=actual, filename=name,
                   sha256=hashlib.sha256(data).hexdigest(), bytes=len(data))
        contexts.append(entry)
        print(json.dumps(entry),flush=True)
    (args.output/'contexts.json').write_text(json.dumps(dict(model=args.model, contexts=contexts,
        calibration='count_tokens with reference system text and a short acknowledgement user message'),indent=2))


if __name__ == '__main__':
    main()
