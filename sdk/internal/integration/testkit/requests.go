package testkit

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func ConversationMessages(req model.Request) []model.Message {
	var messages []model.Message
	for _, msg := range req.Input().Messages {
		if msg.Role() != model.Developer {
			messages = append(messages, msg)
		}
	}
	return messages
}

func NewPromptSession(t *testing.T, workingDir string, setup sdk.Agent) (*sdk.Session, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	session, err := sdk.NewSession(ctx, &setup, sdk.SessionConfig{WorkingDir: workingDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelClose()
		if err := session.Close(closeCtx); err != nil {
			t.Errorf("close session: %v", err)
		}
	})
	return session, ctx
}

func RuntimeTextIn(req model.Request, text string) bool {
	for _, msg := range req.Input().Messages {
		if msg.Role() == model.Developer && strings.Contains(msg.Text(), text) {
			return true
		}
	}
	return false
}
