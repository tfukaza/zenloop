"""Run one paired Sonnet 5.5 cache refresh pilot against Anthropic Messages."""

import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import math
import os
from pathlib import Path
import threading
import time
import urllib.request
import uuid

MODEL = "claude-sonnet-5-5"
SIZES = (10_000, 100_000, 200_000, 500_000, 800_000)
BUDGET_USD = 20
DISPATCH_TOLERANCE_SECONDS = 10
TOOLS = [{
    "name": "wait_for_build",
    "description": "Wait for the local build and return its receipt.",
    "input_schema": {"type": "object", "properties": {}, "additionalProperties": False},
}]


def api(key, route, body):
    request = urllib.request.Request(
        "https://api.anthropic.com/v1/messages" + route,
        data=json.dumps(body).encode(),
        headers={"x-api-key": key, "anthropic-version": "2023-06-01",
                 "Content-Type": "application/json"},
    )
    with urllib.request.urlopen(request, timeout=180) as response:
        return json.load(response)


def charge(usage):
    return (
        usage["input_tokens"] * 2
        + usage["cache_creation_input_tokens"] * 2.5
        + usage["cache_read_input_tokens"] * 0.1
        + usage["output_tokens"] * 10
    ) / 1_000_000


def fixture(source, target, marker):
    copies = target // len(source) + 1
    prefix = (source * copies)[:target]
    return {
        "model": MODEL,
        "thinking": {"type": "between_tools"},
        "tools": TOOLS,
        "tool_choice": {"type": "auto"},
        "system": [{"type": "text", "text": marker + "\n" + prefix,
                    "cache_control": {"type": "ephemeral", "ttl": "5m"}}],
        "messages": [{"role": "user", "content":
                      "Call wait_for_build once now. When it finishes, reply with its exact receipt."}],
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--fixture", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--sizes", nargs="+", type=int, choices=SIZES, default=SIZES)
    parser.add_argument("--arm", choices=("cold", "refresh"))
    parser.add_argument("--budget-usd", type=float, default=BUDGET_USD)
    parser.add_argument("--prior-spend-usd", type=float, default=0)
    parser.add_argument("--prior-uncertain-usd", type=float, default=0)
    parser.add_argument("--stagger-seconds", type=int, default=0,
                        help="Start independent arms this many seconds apart, or 0 for serial")
    args = parser.parse_args()
    if not (math.isfinite(args.budget_usd)
            and 0 <= args.prior_spend_usd + args.prior_uncertain_usd < args.budget_usd
            and args.prior_spend_usd >= 0 and args.prior_uncertain_usd >= 0
            and args.stagger_seconds >= 0):
        parser.error("invalid spend or stagger")
    key = os.getenv("ANTHROPIC_API_KEY")
    if not key:
        parser.error("ANTHROPIC_API_KEY is missing")
    source = args.fixture.read_text()
    if not source:
        parser.error("fixture is empty")

    spent = args.prior_spend_usd
    reserved = args.prior_uncertain_usd
    stopped = threading.Event()
    lock = threading.Lock()
    with args.output.open("x") as log:
        def record(**fields):
            with lock:
                log.write(json.dumps(fields) + "\n")
                log.flush()

        record(event="configuration", model=MODEL, sizes=args.sizes,
               fixture_sha256=hashlib.sha256(args.fixture.read_bytes()).hexdigest(),
               prior_spend_usd=spent, prior_uncertain_usd=reserved,
               stagger_seconds=args.stagger_seconds, budget_usd=args.budget_usd, arm=args.arm)

        def count(body):
            return api(key, "/count_tokens", body)["input_tokens"]

        def send(label, phase, body, limit, deadline=None):
            nonlocal spent, reserved
            if stopped.is_set():
                return None
            tokens = count(body)
            reserve = (tokens * 1.05 * 2.5 + limit * 10) / 1_000_000
            started = time.time()
            if deadline is not None and started > deadline + DISPATCH_TOLERANCE_SECONDS:
                record(event="late", arm=label, phase=phase, scheduled=deadline, at=started)
                print(f"{label} {phase} missed the timing window", flush=True)
                if phase == "refresh":
                    return None
            with lock:
                if stopped.is_set():
                    return None
                if spent + reserved + reserve > args.budget_usd:
                    stopped.set()
                    raise RuntimeError(
                        f"{label} {phase} requires ${spent + reserved + reserve:.4f} total "
                        f"reservation against the ${args.budget_usd:.2f} cap"
                    )
                reserved += reserve
            print(f"{label} {phase}", flush=True)
            try:
                request = {**body, "max_tokens": limit}
                response = api(key, "", request)
                cost = charge(response["usage"])
            except Exception as error:
                stopped.set()
                record(event="request_error", arm=label, phase=phase, sent=started,
                       reserved_usd=reserve, error=str(error))
                raise
            received = time.time()
            with lock:
                spent += cost
                reserved -= reserve
                if cost > reserve or spent + reserved > args.budget_usd:
                    stopped.set()
                running_spend = spent
            record(event="response", arm=label, phase=phase, scheduled=deadline,
                   sent=started, received=received, counted_input=tokens,
                   request_sha256=hashlib.sha256(json.dumps(request).encode()).hexdigest(),
                   response=response, cost_usd=cost, spent_usd=running_spend)
            return response

        def run_arm(size, arm, delay):
            if stopped.wait(delay):
                return
            label = f"{size}-{arm}"
            marker = uuid.uuid4().hex
            length = 4 * size
            for _ in range(4):
                body = fixture(source, length, marker)
                measured = count(body)
                if abs(measured - size) <= size * 0.02:
                    break
                length = int(length * size / measured)
            else:
                raise RuntimeError(f"could not qualify fixture size {size}")

            seed = send(label, "seed", body, 256)
            started = time.time()
            if seed is None:
                return
            calls = [block for block in seed["content"] if block["type"] == "tool_use"]
            if len(calls) != 1 or calls[0]["name"] != "wait_for_build":
                record(event="receipt", arm=label, success=False, reason="unexpected tool call")
                return

            if arm == "refresh":
                deadline = started + 240
                if stopped.wait(max(0, deadline - time.time())):
                    return
                send(label, "refresh", body, 0, deadline)

            deadline = started + 360
            if stopped.wait(max(0, deadline - time.time())):
                return
            receipt = "build-ok-" + marker
            messages = body["messages"] + [
                {"role": "assistant", "content": seed["content"]},
                {"role": "user", "content": [{"type": "tool_result",
                    "tool_use_id": calls[0]["id"], "content": receipt}]},
            ]
            result = send(label, "resume", {**body, "messages": messages}, 256, deadline)
            if result is None:
                return
            success = any(receipt in block.get("text", "") for block in result["content"])
            record(event="receipt", arm=label, success=success)
            print(f"{label} receipt verified: {success}", flush=True)

        def guarded_arm(size, arm, delay):
            try:
                run_arm(size, arm, delay)
            except Exception:
                stopped.set()
                raise

        arms = [
            (size, arm)
            for size in args.sizes
            for arm in (("cold", "refresh") if SIZES.index(size) % 2 == 0 else ("refresh", "cold"))
            if args.arm is None or arm == args.arm
        ]
        if args.stagger_seconds:
            with ThreadPoolExecutor(max_workers=len(arms)) as pool:
                futures = [
                    pool.submit(guarded_arm, size, arm, index * args.stagger_seconds)
                    for index, (size, arm) in enumerate(arms)
                ]
                for future in futures:
                    future.result()
        else:
            for size, arm in arms:
                guarded_arm(size, arm, 0)
        if stopped.is_set():
            raise RuntimeError("request admission stopped")


if __name__ == "__main__":
    main()
