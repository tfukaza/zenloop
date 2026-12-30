// Command workflow builds a workflow in Go, compiles it against a host-supplied
// resolver, and runs it on one session. The reviewer, its skill, and the broker
// also come from the host. It uses a deterministic model and needs no credentials.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing/fstest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/workflow"
)

type reviewer struct{}

func (reviewer) ModelID() string { return "local-example" }
func (reviewer) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "Review complete."}), StopReason: model.Complete}, nil
}

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) (err error) {
	instructions, err := skill.Load(fstest.MapFS{
		"SKILL.md": &fstest.MapFile{Data: []byte("---\nname: review\ndescription: Review supplied work\n---\nCheck the result.\n")},
	})
	if err != nil {
		return err
	}
	flow := workflow.Workflow{
		Name: "review",
		Steps: []workflow.Step{{
			Name:   "check",
			Invoke: &workflow.Invoke{Definition: "reviewer", Instruction: "Review the supplied work."},
		}},
		Output: map[string]string{"report": "steps.check.text"},
	}
	program, err := workflow.Compile(ctx, "review", flow, func(_ context.Context, _ string, reference string) (string, workflow.RunTarget, error) {
		if reference != "reviewer" {
			return "", workflow.RunTarget{}, fmt.Errorf("unknown recipe %q", reference)
		}
		return reference, workflow.RunTarget{Agent: reference}, nil
	})
	if err != nil {
		return err
	}
	broker, err := embedded.New(ctx, messaging.Config{Limits: messaging.Limits{
		MaxAgents: 8, MaxChannels: 8, MaxPendingMessages: 32, MaxPendingBytes: 65536,
		MaxInboxMessages: 16, MaxInboxBytes: 32768, MaxMessageBytes: 4096,
	}})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, broker.Close(context.WithoutCancel(ctx))) }()
	params := agentctx.AgentParameters{Model: reviewer{}}
	root := &sdk.Agent{Parameters: params, Subagents: []*sdk.Agent{{Name: "reviewer", Description: "Reviews supplied work", Parameters: params, Skills: []skill.Definition{instructions}}}}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{Messaging: broker})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, session.Close(context.WithoutCancel(ctx))) }()
	result, err := workflow.NewRunner(session, nil).Run(ctx, program, nil)
	if err != nil {
		return err
	}
	fmt.Println(result["report"])
	return nil
}
