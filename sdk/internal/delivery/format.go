// Package delivery formats broker messages for the agent conversation.
package delivery

import (
	"strings"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

// Format preserves message headers and bodies within the rendered byte budget.
func Format(messages []messaging.Message, maxBytes int) (string, error) {
	size := 0
	for _, message := range messages {
		for _, part := range []string{"[Message ", string(message.ID), " from ", message.From, " to ", string(message.Queue), "]\n", message.Body, "\n"} {
			if len(part) > maxBytes-size {
				return "", messaging.ErrTooLarge
			}
			size += len(part)
		}
	}
	var text strings.Builder
	text.Grow(size)
	for _, message := range messages {
		text.WriteString("[Message ")
		text.WriteString(string(message.ID))
		text.WriteString(" from ")
		text.WriteString(message.From)
		text.WriteString(" to ")
		text.WriteString(string(message.Queue))
		text.WriteString("]\n")
		text.WriteString(message.Body)
		text.WriteByte('\n')
	}
	return text.String(), nil
}
