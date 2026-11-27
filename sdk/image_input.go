package sdk

import (
	"fmt"
	"github.com/tfukaza/zenloop/sdk/model"
	"slices"
)

// UserMessage supplies either legacy text or ordered multipart input.
type UserMessage struct {
	Text    string              `json:"text,omitempty"`
	Content []model.ContentPart `json:"content,omitempty"`
}

func (v UserMessage) freeze() (UserMessage, int, error) {
	if v.Text != "" && v.Content != nil {
		return v, 0, fmt.Errorf("text and content are mutually exclusive")
	}
	v.Content = slices.Clone(v.Content)
	n := len(v.Text)
	for _, p := range v.Content {
		if !p.Image.Empty() && p.Text != "" {
			return v, 0, fmt.Errorf("content part cannot contain text and image")
		}
		n += len(p.Text) + p.Image.Len()
	}
	return v, n, nil
}

// StartInput starts an assignment with independently owned multipart input.
func (a *Session) StartInput(v UserMessage) error {
	v, _, err := v.freeze()
	if err != nil {
		return err
	}
	_, err = a.startInput(v)
	return err
}

func sameImageMessages(a, b model.Request) bool {
	if a.Messages().Len() != b.Messages().Len() {
		return false
	}
	for i, m := range a.Messages().All() {
		if !m.Equal(b.Messages().At(i)) {
			return false
		}
	}
	return true
}
