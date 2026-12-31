# Tool discovery: inline schemas versus describe

This experiment compares complete search definitions with search metadata plus an
optional `describe_tool`. Both arms use a real SDK session and native tool calls,
identical exact-name activation, and deterministic local business tools. Describe
is optional because activation itself exposes input schemas. No production APIs
are changed.

The 12 fixtures cross 1/8 matching tools, small/complex schemas, and one/independent/
dependent tool workflows in a 100-tool catalog. Each session executes six tasks:
discovery followed by five uses of the same tools with new arguments. Actual
execution and opaque receipts, not plausible prose alone, establish success.

Caching enabled (production defaults) and disabled are separate conditions. Initial
requests are **fresh-session**, not guaranteed cold-cache measurements: native tool
prefixes may be shared despite session namespaces. Read/write counters are evidence
of caching. A zero-hit experiment cannot answer the hot-cache question. Inspect
complex-schema hits before drawing conclusions; do not add unrelated padding.

## Offline qualification

From the checkout root:

```sh
go test -race ./experiments/tool-discovery
python3 -m unittest discover -s experiments/tool-discovery -p 'test_*.py' -v
go build -o bin/tool-discovery ./experiments/tool-discovery
```

## Pricing and live execution

Supply a JSON pricing file with `model`, `currency` (`USD`), `date`, `service_tier`,
and numeric `input_per_million`, `cache_read_per_million`,
`cache_write_per_million`, `output_per_million`. Obtain applicable current prices
from the provider before running; the experiment does not embed prices. Model
should initially be `claude-sonnet-4-5-20250929`. Do not use zero placeholder rates
for a paid run. Charges calculated from usage are estimates, not billing records.

A five-repeat schedule has 240 sessions and 1,440 tasks. Preview without inference:

```sh
python3 experiments/tool-discovery/run.py --worker bin/tool-discovery \
  --pricing /path/to/pricing.json --budget-usd 10 \
  --output bin/discovery-pilot --dry-run
```

Only after authorizing a specific budget, use the same command with `--live`
instead of `--dry-run`, and provide `ANTHROPIC_API_KEY` via the environment.
The example budget is illustrative, not authorization. The worker reserves input
at the most expensive applicable rate plus maximum output before each generation.
Uncertain usage or failed requests stop execution with conservative reserved cost.
No automatic retries or replacement of failed sessions are performed. A priced model refusal is retained as a failed session; the remaining scheduled
sessions continue. Budget or uncertain accounting stops the experiment. Use
`--resume` only to continue unattempted sessions with unchanged binary, schedule,
pricing, and total budget; it never replaces prior attempts. A fresh run needs a
new output directory.

The controller freezes pricing, schedule, revision/dirty state, and worker SHA-256.
Each session retains JSONL events and stderr. Request evidence excludes credentials.
Keep outputs local unless reviewed for potentially sensitive generated content.

## Interpretation

`results.json` retains every attempt. `summary.json` reports spend, successful tasks,
spend per success (including failures), timing checkpoints at tasks 1/2/6, and paired
inline-minus-describe cost/token/latency/success differences by fixture and caching
condition. Bootstrap intervals resample whole paired sessions; five repeats remain
exploratory. Missing cache counters are unknown, never zero.

Examine task 1 versus follow-ups, cache read/write coverage, native tool-list changes,
actual describe calls, and cumulative costs. Request generation and extra provider
round trips belong in describe overhead; schema replay and cache creation/read
charges belong in inline overhead. Fewer tokens do not necessarily mean lower cost.
Do not pool cache-enabled and disabled conditions or exclude failure spending.
Report any crossover, workload-dependent tradeoff, or inconclusive result. Confirm
promising findings with a separately fixed sample before changing the product.

Next experiments, in order: lazy versus upfront exposure; pagination strategy/page
size; compaction retention; parallel calls; error recovery; delegation. All report
success, dollar cost, tokens, and latency. Existing resource benchmarks and
SWE-bench remain complementary evidence.

## Implementation boundaries

Match count is per role-specific search (`shop products` or `shop shipping`),
so two-tool workflows can discover both roles. Search returns a bounded complete
list from the fixed 100-tool catalog; this first experiment deliberately has no
pagination, avoiding another independent variable. Both arms use the same bound.

The model wrapper replaces SDK-generated system guidance as well as filtering
native definitions: registered hidden schemas otherwise leak through the generated
prompt. This is an experiment-local adapter, not a production discovery feature.

Budget admission performs an extra remote token-count request before generation.
Events preserve this time; task `agent_elapsed_seconds` subtracts it from wall time.
Reports use that derived time for the speed comparison and retain admission and
wall timing separately. This subtraction removes measured overhead; it cannot undo
possible provider/cache effects of extra count requests. Frozen pricing currently
requires standard service tier. Unknown accounting stops the run conservatively.

## Shopping scenario and live qualification

The current fixture uses a fictional stationery shop: product lookups and shipping
estimates are local, read-only simulations. No store, customer account, order,
payment, or network service is involved in the fixture tools. The one-tool case
looks up a product; independent calls look up products and shipping; dependent
shipping requires the product lookup receipt. Receipts and execution checks still
establish actual invocation. The previous ledger run is retained separately as
failed qualification evidence and must not be pooled with shopping results.

Use worker `--tasks 1` for a single-task live qualification before the fixed
six-task comparison. Keep qualification spend within the same overall budget.

For a balanced screening run before the larger pilot, use controller `--quick
--repeats 1`. This fixes one eight-match complex dependent fixture in advance and
runs both variants with caching enabled/disabled, six tasks each (four sessions).
It gives descriptive first-use/follow-up measurements, not statistical confirmation
or coverage of the full task matrix.

## Shared-context sweep

`prepare_context.py --output NEW_DIRECTORY` calibrates fictional stationery
reference documents with the same model's count endpoint (no generation), writing
`contexts.json` and hashed UTF-8 files. Default background targets are 8,000,
32,000, and 128,000 tokens, within 3% and using complete catalog records. These
are reference-only counts with a short count-probe message; real first-request
counts also include instructions, tool definitions, and the task. Record both.

Run the controller with `--context-manifest NEW_DIRECTORY/contexts.json --quick
--repeats 1` to compare the same dependent eight-match complex fixture at each
size. This fixes 12 sessions before collecting results, both variants/cache states
and six tasks each. Shared reference bytes are identical within every pair, frozen
inside the output and verified on resume. Summary and paired keys include size.

Report first-use, follow-up, and cumulative dollar costs, both absolute and
percentage differences, with actual cache counters and request counts. One sample
per condition is descriptive, not statistical confirmation. Native loading may
change cache eligibility even for otherwise stable shared references. Worker input
counts above 200,000 stop before inference so frozen standard prices remain
applicable. Context-limit and incomplete attempts remain findings, never paired
with a different size. Subtract earlier spending from the overall authorized
budget before setting this run's budget.

### Optional-arguments control

Use `--simple-arguments --cache-only` with the same context manifest and `--quick
--repeats 1` for six predeclared sessions. This is a distinct experiment: complex
nested options and annotation definitions remain in search/native schemas, but
only the item and dependent receipt are required. The prompt asks the agent to
omit optional fields; supplied options still receive the original validation.
This isolates schema/context cost from nested-argument formatting demands. It does
not replace quality failures in the original task. Control identity is recorded
in jobs and included in grouping/pair keys. Describe remains optional.

## Production search/load variant

Pass `--production-load` to the controller to compare inline search with the real
SDK deferred-tool flow (`--variant load` in the worker). Business tools register
in `Agent.DeferredTools`. The experiment registers `tool_search` to return
matching names, then the SDK’s `load_tools` exposes the selected schemas. The model wrapper leaves production definitions/system metadata intact
so qualification can detect schema leaks. Legacy inline/describe variants retain
their experiment-local filtering and activation. Keep these experiments separate:
the production load result acknowledges exposure without duplicating schemas,
whereas the old describe result returned schemas and required exact-name search.
No new paid run is implied by adding this variant.
