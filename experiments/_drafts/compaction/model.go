package main

import (
	"context"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/compaction"
	"github.com/tfukaza/zenloop/sdk/model"
)

type compactor struct{ c *compaction.Compactor }

func makeCompactor(m model.Model) (*compactor, error) {
	c, e := compaction.New(compaction.Config{InputWindowTokens: maxInputTokens, TargetTokens: 28000, KeepRecentMessages: 6, SummaryTokens: 2048, MaxSummaryCalls: maxSummaryCalls, Model: m, SummaryInputWindowTokens: maxInputTokens})
	if e != nil {
		return nil, e
	}
	return &compactor{c}, nil
}
func (c *compactor) Compact(ctx sdk.ContextManagementContext) error { return c.c.Compact(ctx) }
func (m *meteredModel) ModelID() string                             { return m.Model.ModelID() }
func (m *meteredModel) CountInputTokens(ctx context.Context, r model.Request) (model.TokenCount, error) {
	return m.Model.CountInputTokens(ctx, r)
}
