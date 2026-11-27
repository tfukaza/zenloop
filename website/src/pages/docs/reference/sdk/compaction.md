---
layout: ../../../../layouts/Docs.astro
title: "sdk/compaction API"
---

# sdk/compaction API


Import `github.com/tfukaza/zenloop/sdk/compaction`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/compaction)

```go
package compaction // import "github.com/tfukaza/zenloop/sdk/compaction"

Package compaction supplies an optional context-management policy. The core SDK
does not import it. Compact is suitable for AgentCallbacks.ManageContext.

TYPES

type Compactor struct {
	// Has unexported fields.
}
    Compactor is an immutable policy safe to share across concurrent agents.

func New(cfg Config) (*Compactor, error)
    New validates configuration without inference or counting requests.

func (c *Compactor) Compact(ctx sdk.ContextManagementContext) (err error)
    Compact leaves history untouched unless a complete validated replacement
    fits the target budget. It owns logging and auxiliary usage accounting.
    Estimates cannot guarantee a provider will accept the resulting request.

type Config struct {
	// Images enables native image input for the summarizer independently of the agent.
	Images                   bool
	InputWindowTokens        int64
	TargetTokens             int64
	KeepRecentMessages       int
	SummaryTokens            int64
	MaxSummaryCalls          int
	Model                    model.Model
	SummaryInputWindowTokens int64
	Prompt                   string
	Timeout                  time.Duration
	Logger                   *slog.Logger
}
    Config selects budgets in input tokens, independently of a model's output
    cap. Zero optional budgets select defaults. A separate Model requires its
    own input ceiling. Model and Logger are shared; the remaining configuration
    is copied.
```
