package sdk_test

import (
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
)

func resultText(result model.ToolResult) string {
	if result.HasError() {
		return result.Error().Message
	}
	var output struct {
		Text         string `json:"text"`
		Instructions string `json:"instructions"`
	}
	if result.Data().Decode(&output) == nil {
		if output.Instructions != "" {
			return output.Instructions
		}
		if output.Text != "" {
			return output.Text
		}
	}
	return result.Data().String()
}

func historyText(messages model.List[model.Message]) string {
	var text strings.Builder
	for _, message := range messages.All() {
		text.WriteString(message.Text())
		text.WriteByte('\n')
	}
	return text.String()
}
