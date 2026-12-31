package testkit

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// openSession opens a session whose close is checked when the test ends.
func OpenSession(t *testing.T, root *sdk.Agent, cfg sdk.SessionConfig) *sdk.Session {
	t.Helper()
	s, err := sdk.NewSession(t.Context(), root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Errorf("close session: %v", err)
		}
	})
	return s
}

func MustSession(t *testing.T, cfg sdk.Agent, providers ...*tracing.Provider) *sdk.Session {
	t.Helper()
	config := sdk.SessionConfig{}
	if len(providers) > 0 {
		config.Tracing = providers[0]
	}
	a, err := sdk.NewSession(context.Background(), &cfg, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	return a
}

func AwaitSignal(t *testing.T, signal <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func AwaitError(t *testing.T, result <-chan error, label string) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
		return nil
	}
}

func ResultText(result model.ToolResult) string {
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

func HistoryText(messages model.List[model.Message]) string {
	var text strings.Builder
	for _, message := range messages.All() {
		text.WriteString(message.Text())
		text.WriteByte('\n')
	}
	return text.String()
}

func ChildDefinition(name string) *sdk.Agent {
	return &sdk.Agent{Name: name, Description: "Description of " + name, Parameters: agentctx.AgentParameters{
		Model: ModelFunc(func(context.Context, model.Request) (model.Response, error) {
			return model.Response{}, errors.New("child model must not run")
		}),
	}}
}

// Run starts a text assignment and waits for the session to settle.
func Run(s *sdk.Session, ctx context.Context, text string) (sdk.SessionResult, error) {
	if err := s.Start(text); err != nil {
		return sdk.SessionResult{}, err
	}
	return s.Wait(ctx)
}

// StartChild prepares and starts one declared child of a test session.
func StartChild(t *testing.T, parent *sdk.Session, name, instruction string) *sdk.Session {
	t.Helper()
	children, err := parent.PrepareChildren(sdk.SpawnRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	child := children[0]
	if err := child.Start(instruction); err != nil {
		t.Fatal(err)
	}
	return child
}

// WaitUpdate submits a change and waits for its application receipt.
func WaitUpdate(a *sdk.Session, ctx context.Context, update sdk.AgentUpdate) error {
	operation, err := a.Update(ctx, update)
	if err != nil {
		return err
	}
	return operation.Wait(ctx)
}
