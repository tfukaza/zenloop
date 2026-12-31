// Package background projects completed and running background work into the conversation.
package background

import (
	"encoding/xml"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

type Completion struct {
	EndSource agentctx.RunEndAction
	ID        string
	Kind      work.Kind
	Name      string
	Status    work.Status
	Text      string
	Data      tool.Result
	Err       error
}

const CleanupKind work.Kind = "agent_cleanup"

func (c Completion) render() string {
	var b strings.Builder
	b.WriteString("<background-result id=\"")
	_ = xml.EscapeText(&b, []byte(c.ID))
	b.WriteString("\" kind=\"")
	_ = xml.EscapeText(&b, []byte(c.Kind))
	b.WriteString("\" name=\"")
	_ = xml.EscapeText(&b, []byte(c.Name))
	b.WriteString("\">")
	if c.Status != "" {
		b.WriteString("<status>")
		b.WriteString(string(c.Status))
		b.WriteString("</status>")
	}
	b.WriteString("<output>")
	if c.Kind == work.ToolKind {
		result := model.ToolResultInput{CallID: c.ID, Name: c.Name, Data: c.Data.Data, Content: c.Data.Content}
		if c.Err != nil {
			result.Error = &model.ToolError{Message: c.Err.Error()}
		}
		_ = xml.EscapeText(&b, []byte(model.NewToolResult(result).Envelope()))
	} else {
		_ = xml.EscapeText(&b, []byte(c.Text))
	}
	b.WriteString("</output>")
	if c.Err != nil {
		b.WriteString("<error>")
		_ = xml.EscapeText(&b, []byte(c.Err.Error()))
		b.WriteString("</error>")
	}
	b.WriteString("</background-result>")
	return b.String()
}

// Message retains text, tool results, and image parts for the parent conversation.
func (c Completion) Message() model.Message {
	input := model.MessageInput{Role: model.User, Text: c.render()}
	if c.Kind == work.ToolKind {
		result := model.ToolResultInput{CallID: c.ID, Name: c.Name, Data: c.Data.Data, Content: c.Data.Content}
		if c.Err != nil {
			result.Error = &model.ToolError{Message: c.Err.Error()}
		}
		input.BackgroundResults = []model.ToolResult{model.NewToolResult(result)}
		for _, part := range result.Content {
			if !part.Image.Empty() {
				if input.Content == nil {
					input.Content = []model.ContentPart{{Text: input.Text}}
				}
				input.Content = append(input.Content, part)
			}
		}
	}
	return model.NewMessage(input)
}

// Notice renders the work that is still running.
func Notice(running []work.Info) string {
	var b strings.Builder
	for _, i := range running {
		if b.Len() == 0 {
			b.WriteString("<background-work>\n")
		}
		fmt.Fprintf(&b, "<%s id=\"", i.Kind)
		_ = xml.EscapeText(&b, []byte(i.ID))
		b.WriteString("\" name=\"")
		_ = xml.EscapeText(&b, []byte(i.Name))
		if i.State != "" {
			b.WriteString("\" state=\"")
			_ = xml.EscapeText(&b, []byte(i.State))
			b.WriteString("\" />\n")
		} else {
			b.WriteString("\" status=\"running\" />\n")
		}
	}
	if b.Len() == 0 {
		return ""
	}
	b.WriteString("</background-work>")
	return b.String()
}
