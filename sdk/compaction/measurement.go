package compaction

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

// estimate counts UTF-8 bytes, framing and JSON tool schemas. Opaque native
// replay is intentionally not guessed; the result is always labeled an estimate.
func estimate(req model.Request) model.TokenCount {
	return model.TokenCount{Known: true, Tokens: (estimateBytes(req) + 3) / 4, Source: model.TokenSourceLocalEstimate, Accuracy: model.TokenAccuracyEstimate}
}

func estimateBytes(req model.Request) int64 {
	size := int64(req.PreparedSystemPrompt().Len()) + 128
	size += messageBytes(req.Messages())

	data, _ := json.Marshal(req.Tools())
	size += int64(len(data)) + toolUpdateBytes(req.ToolUpdates())
	return size
}

func sameModel(a, b model.Model) bool {
	if a == nil || b == nil {
		return false
	}
	t := reflect.TypeOf(a)
	return t == reflect.TypeOf(b) && reflect.ValueOf(a).Comparable() && reflect.ValueOf(b).Comparable() && a == b
}

func hybrid(c sdk.ContextManagementContext) model.TokenCount {
	req := c.Request.Request()
	previous := c.Previous
	if previous == nil || previous.Request == nil || !sameModel(previous.Model, c.Agent.Parameters.Model) {
		return estimate(req)
	}
	count := previous.Request.CachedTokenCount()
	if !count.Known {
		return estimate(req)
	}
	old := previous.Request.Request()
	if !old.IsPrefixOf(req) {
		return estimate(req)
	}
	updates := req.ToolUpdates()
	addedUpdates := updates.Slice(old.ToolUpdates().Len(), updates.Len())
	extra := req.Messages().Slice(old.Messages().Len(), req.Messages().Len())
	added := (messageBytes(extra) + toolUpdateBytes(addedUpdates) + 3) / 4
	count.Tokens += min(added, math.MaxInt64-count.Tokens)
	if extra.Len() > 0 && extra.At(0).Role() == model.Assistant && previous.OutputTokens > 0 {
		visible := (messageBytes(extra.Slice(0, 1)) + 3) / 4
		added = max(0, previous.OutputTokens-visible)
		count.Tokens += min(added, math.MaxInt64-count.Tokens)
	}
	count.Source = model.TokenSourceReportedPlusEstimate
	count.Accuracy = model.TokenAccuracyEstimate
	return count
}

func (c *Compactor) measure(ctx sdk.ContextManagementContext, p *model.PreparedRequest, useHybrid bool) (model.TokenCount, error) {
	var count model.TokenCount
	if useHybrid {
		count = hybrid(ctx)
	} else {
		count = estimate(p.Request())
	}
	if !useHybrid || count.Tokens >= c.config.InputWindowTokens*4/5 {
		native, err := c.nativeCount(ctx, p)
		if err != nil {
			return model.TokenCount{}, err
		}
		if native.Known {
			return native, nil
		}
	}
	return count, nil
}

func (c *Compactor) nativeCount(parent context.Context, p *model.PreparedRequest) (model.TokenCount, error) {
	ctx, cancel := context.WithTimeout(parent, c.config.Timeout)
	defer cancel()
	count, err := p.TokenCount(ctx)
	if errors.Is(err, model.ErrTokenCountingUnsupported) {
		return model.TokenCount{}, nil
	}
	if err != nil {
		return model.TokenCount{}, err
	}
	return count, nil
}

func definitionBytes(definitions model.List[model.ToolDefinition]) int64 {
	var size int64
	for _, d := range definitions.All() {
		size += int64(len(d.Name())+len(d.Description())+d.Parameters().Len()+d.OutputSchema().Len()) + 64
	}
	return size
}

func toolUpdateBytes(updates model.List[model.ToolUpdate]) int64 {
	var size int64
	for _, update := range updates.All() {
		size += definitionBytes(update.Added) + 64
		for _, name := range update.Removed.All() {
			size += int64(len(name)) + 24
		}
	}
	return size
}

// messageBytes estimates framing without serializing accumulated tool payloads.
func messageBytes(messages model.List[model.Message]) int64 {
	var size int64
	for _, m := range messages.All() {
		size += int64(len(m.Role())+m.PreparedText().Len()) + 32
		size += imageEstimateBytes(m.Content())
		for _, reasoning := range m.Reasoning().All() {
			size += int64(len(reasoning)) + 8
		}
		for _, call := range m.ToolCalls().All() {
			size += int64(len(call.ID())+len(call.Name())+call.Arguments().Len()) + 32
		}
		for _, result := range m.ToolResults().All() {
			size += definitionBytes(result.SchemaTools())
			visibleBytes := result.DataLen()
			if result.Content() != nil {
				visibleBytes = len(model.ContentText(result.Content()))
			}
			size += int64(2*len(result.CallID())+len(result.Name())+visibleBytes) + 80
			size += imageEstimateBytes(result.Content())
			if result.HasError() {
				size += int64(len(result.Error().Message)) + 16
			}
			if result.HasWork() {
				info := result.Work()
				size += int64(len(info.ID)+len(info.Kind)+len(info.Name)+len(info.AgentID)+len(info.InvokedByAgentID)+len(info.OriginTaskID)+len(info.Status)) + 128
			}
		}
	}
	return size
}

// imageEstimateBytes adds a deliberately approximate dimension-based image allowance.
// The byte-equivalent feeds the existing estimated /4 counter, never base64 text.
func imageEstimateBytes(parts []model.ContentPart) int64 {
	var n int64
	for _, p := range parts {
		if !p.Image.Empty() {
			n += 4 * (4096 + 4*int64((p.Image.Width()+31)/32)*int64((p.Image.Height()+31)/32))
		}
	}
	return n
}
