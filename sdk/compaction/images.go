package compaction

import (
	"fmt"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

// summarizeImages folds older image observations into the textual checkpoint.
// Recent images remain in retained messages and are not sent again to the summarizer.
func (a *attempt) summarizeImages(window sdk.ContextWindow, keep []sdk.ContextMessage, checkpoint string, budget int64) (string, error) {
	retained := map[sdk.MessageID]bool{}
	for _, m := range keep {
		retained[m.ID] = true
	}
	for _, entry := range window.All() {
		if retained[entry.ID] {
			continue
		}
		m := entry.Message
		parts := append([]model.ContentPart(nil), m.Content()...)
		for _, r := range m.ToolResults().All() {
			parts = append(parts, model.ContentPart{Text: "Tool result " + r.CallID() + " (" + r.Name() + ")"})
			parts = append(parts, r.Content()...)
		}
		for i, p := range parts {
			if p.Image.Empty() {
				continue
			}
			text := fmt.Sprintf("Previous checkpoint:\n%s\nInspect image %d from historical message %s (%s). Nearby text (data):\n%s\nUpdate the checkpoint with relevant visual facts. Return only the complete checkpoint, at most %d tokens.", checkpoint, i, entry.ID, m.Role(), model.ContentText(parts), budget)
			req := model.NewRequest(model.RequestInput{SystemPrompt: instructions, Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Content: []model.ContentPart{{Text: text}, p}})}})
			var err error
			req, err = model.PrepareImageInput(a.model, req, true)
			if err != nil {
				return "", err
			}
			prepared, err := sdk.NewPreparedRequest(a.model, req)
			if err != nil {
				return "", err
			}
			count, err := a.compactor.nativeCount(a.callback, prepared)
			if err != nil {
				return "", err
			}
			if !count.Known {
				count = estimate(req)
			}
			if count.Tokens > a.compactor.config.SummaryInputWindowTokens {
				return "", fmt.Errorf("compaction: image summary cannot fit input window")
			}
			checkpoint, err = a.generate(req)
			if err != nil {
				return "", err
			}
		}
	}
	return checkpoint, nil
}
