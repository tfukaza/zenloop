# Spec 2 · Runtime updates in retained context

**Implemented in the SDK and Code.** See [stable system prompts](system-prompt-metadata.md),
[the OpenAI pilot](../../experiments/prompt-placement/README.md), and
[the OpenCode and Pi review](../../sdk/README.md#how-opencode-and-pi-expose-runtime-changes).

## Admission and placement

When a runtime change becomes visible to an agent, record the change once in
that agent's `ContextWindow`. Use one entry for each affected entity with a
runtime-owned kind, stable message ID, entity key, revision, and operation
(available or removed). Distinguish declared subagents from live
instances and stable channel IDs from display names. The text gives the model
only what it needs to recognize, use, or rediscover the entity. Tools, skills,
MCP servers, agents, and channels use the same entry format.

## Catalog ownership

Each feature owns its live catalog and authorization. Use the same committed,
agent-visible state to produce context deltas and construct the compacted
baseline. Key records by resource kind and canonical ID. Allocate monotonically increasing revisions per agent
and make each revision a complete replacement or removal, so replay never has to
merge partial fields. A change to display text alone preserves the key. An ID
replacement removes the old ID and adds the new one in the same commit.

Configuration reports effective catalog changes, deferred loading reports tools
that became callable, and delegation or messaging reports changes to the IDs
this agent can use. Checkpoint an ordered batch with the latest observed catalog and revision clock.
Identical observations add no revisions. Changes between observations coalesce to
the final visible state. Empty diffs and rejected updates emit
no catalog entries. Observe out-of-band changes through the owner's normal
surface. Context records track what the model has been told. Execution and
discovery continue to read the owning feature's live state.

Project entries as clearly marked application context. The typed history entry
supplies provenance. User text that resembles its rendering cannot create a
runtime entry. Escape supplied names and labels and include concise metadata and
a discovery reference. Native definitions carry input schemas, and explicit
skill or MCP reads supply detailed instructions.

Where a mutable value appears in the system baseline, later revisions need a
provider projection that can override that baseline while preserving message
order and the stable prefix. OpenAI's in-conversation developer role is a
candidate for trusted typed facts. Qualify it per adapter and model before
promoting mutable records. For models without a qualified projection, carry
mutable values in retained context through compaction. Render system baseline
facts from trusted typed fields. Keep external descriptions and instructions in
their existing data paths.

At the admission boundary, append runtime records after any new user input or
freshly completed assistant tool-call and result pair. Retain their positions on
later requests. Provider serialization preserves the complete tool exchange and
all previously submitted retained bytes. Configuration rejection and task
continuation use typed runtime events. Ongoing live state uses the
[request-only notice registry](system-notices.md).

Native tool selection, execution, and broker permissions are resolved as before.
An entry records what changed and gives the model a way to find it. Removing the
entry affects conversation memory. The underlying tool, skill, server, agent, or
channel remains independently managed and rediscoverable while authorized.
Conversely, an unavailable entity cannot be used just because its record remains
in history. Provider-native tool declarations can still change the cache prefix.

## Refresh the system prompt at compaction

The initial system prompt contains guidance, cwd, and any explicitly selected
metadata sections. Between compactions, committed runtime changes stay in
retained conversation. Each successful compaction folds the latest relevant
runtime records into a typed baseline attached to the conversation checkpoint.
The next request renders qualified baseline fields as a compact system section.
Later records supersede the baseline by entity key and revision. The refresh
uses the point where the conversation prefix is already being replaced.

Today `ContextMessage.Kind` labels entries, `ContextEditor.Replace` commits a
validated window, and the built-in compactor retains complete recent units and
a checkpoint. Extend that path to store the baseline with the checkpoint and project it into the system prompt on
qualified models. Keep baseline data out of the summary prose.
[Context window](../../sdk/context_window.go) · [Context editor](../../sdk/context_editor.go) · [Current retention](../../sdk/compaction/retention.go) · [Candidate validation](../../sdk/compaction/compaction.go)

1. **Fold the current state.** Combine the prior typed baseline and subsequent
   runtime records by entity key. A newer revision supersedes an older one.
   Freeze the visible state at one admitted boundary and use it for both the next
   baseline and the retained changes that follow it. A removal suppresses
   earlier versions. Emit no removed entity as available, and preserve
   historical actions in the checkpoint when they matter. Keep the latest live
   records by default and protect records with dependencies known to the runtime,
   such as a pending operation or active task binding.
2. **Ask which records can be forgotten.** Supply a bounded manifest of eligible
   IDs and short descriptions to the existing final summary generation. Return
   the checkpoint and an explicit `discard_runtime_context_ids` list. Ask the
   model to discard records that the current task and foreseeable follow-up no
   longer need. Include the manifest in the summary token budget. Preserve
   unreviewed entries and IDs already protected by the runtime.
3. **Build the next baseline and window.** Honor only valid, offered, unprotected
   discard IDs. Missing or invalid decisions preserve the records. Store the
   surviving records with their stable IDs and revisions in deterministic order.
   Render only typed facts such as names, IDs, and discovery entry points in the
   system section. Detailed skill instructions, MCP instructions, and arbitrary
   tool descriptions stay in the usual discovery or tool-result path. Remove
   folded runtime entries from retained messages so each fact appears once.
   Preserve surviving real conversation units and tool exchanges.
4. **Validate and commit together.** Build the candidate request using the new
   system section, compacted history, native schemas, and the original temporary
   suffix. Use that same projection for counting and dispatch. Reuse the guidance
   callback result already obtained for this request. Commit the checkpoint,
   runtime baseline, and retained window in one editor mutation. A failed or
   canceled compaction preserves the old window and its baseline. Entries
   committed after the compaction boundary are admitted as later deltas.

A later compaction can discard a record previously promoted into the system
baseline. Discard leaves the resource independently discoverable within its
existing authorization. Restore projects the saved baseline and later records. A fork carries its
conversation forward and resolves its own identity and channel facts. No general tool is needed for the primary
model to prune records. A custom manager can use the scoped editor and `PrepareWindow` to preserve and
project existing typed facts.

## Long-session benchmark and remaining live evaluation

The five-task OpenAI pilot showed that stable history can preserve thousands
of cached tokens after metadata changes. It also showed a cold first request
when native tool definitions changed. Each retained entry adds tokens to later
requests until compaction discards it. Cached replay still has an input charge.
The number of live entries, tool churn, idle gaps, and compaction frequency
determine the net tradeoff.
An increasing number of permanent entries can dominate the conversation budget.
The pilot's short, simulated compaction leaves long-session economics open.

The [long-prefix benchmark](../../experiments/prompt-placement/README.md#long-context-and-compaction-epoch) found that appending a runtime update saved 84–89% on the first changed routing call at roughly 7k, 20k, and 33k input tokens. Carrying the catalog and refreshing the system baseline after compaction completed the same tasks at nearly identical cost. Both projections shared a live summary and used runner-built windows. Actual SDK compaction and repeated catalog growth remain implementation qualification.

The [500k OpenAI probe](../../experiments/prompt-placement/README.md#500k-input-token-probe)
found a stale route when a user-role update followed a system baseline with
older IDs. The identical developer-role update used the new IDs while reusing
499,945 cached tokens. This is one GPT-6 Luna Flex observation. Include a
conflicting-baseline case in promotion qualification and assert the actual tool
arguments as well as the cache counters.

Extend the existing placement and compaction experiments before selecting limits.
Use 5-, 25-, and 100-task sessions with sparse and frequent changes. Separate
text-only changes from native schema churn. Include warm hits, idle gaps, at
least two real SDK compactions in the 100-task workload, and revisits to older
entities. Compare the same fixtures with rewritten system metadata, retained
records carried past compaction, and a refreshed system baseline with and without
model-directed discard. Use the same native tooling and permissions in each
matched comparison.

- Require correct tool executions and final state, late reuse of still-relevant
  IDs, and rediscovery when a discarded record is needed again. Cover removals,
  permission changes, optional resource noise, and no extra tool call when a
  post-tool request includes a runtime update. Count discovery and retries.
- Check append ordering, duplicate detection, durable restore, editor ownership,
  and scope isolation with scripted providers. Verify a rename retains identity
  and an ID replacement removes the old entry and adds the new one atomically. Assert cacheable request bytes
  stay unchanged before each new entry when the native tools stay unchanged.
- Force repeated compaction, set a small manifest budget, and exercise unknown,
  omitted, stale, and protected IDs in the discard response. Check stable IDs,
  exact baseline record survival, removal precedence, and atomicity on failure.
  Verify that the system block changes only on a successful compaction, that
  later records supersede its values, and that counting matches dispatch.
  Preserve native replay and tool-call/result pairing.
- Report whole-session and per-success spend, cached input, latency, summary
  calls, rediscovery cost, and failure cost. Evaluate model-directed discard
  against keep-all on total spend and task completion. Treat cache misses and
  failures as observations and report warm and cold cohorts separately.

## Cutover

Successful catalog changes now use committed context records. Configuration
failures and one-response continuations use typed task events. The built-in
compactor retains active events and can fold or drop catalog facts independently
of conversation summarization. SDK checkpoints and Code's agent detail API
carry the runtime metadata alongside message content. Model-scoped provider
hooks own tool protocol validation and request projection. The SDK owns
assignment, authorization, and the committed declaration history. Counting and
generation share the accepted projection. A fresh assignment after a dispatched
call ends without a response may project a new prefix.

The [native tool loading benchmark](../../experiments/native-tool-loading/README.md)
separates schema churn from metadata placement. The
[OpenAI replacement report](../../experiments/native-tool-loading/openai-schema-replacement.md)
records the live cache and correctness results.
