// Package agentdirectory provides the model-facing Code agent directory.
package agentdirectory

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	messagingtools "github.com/tfukaza/zenloop/sdk/messaging/tools"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// NewBroker creates Code's bounded embedded messaging broker.
func NewBroker(ctx context.Context) (messaging.Broker, error) {
	return embedded.New(ctx, messaging.Config{Limits: messaging.Limits{
		MaxAgents: 256, MaxChannels: 64, MaxPendingMessages: 4096, MaxPendingBytes: 16 << 20,
		MaxInboxMessages: 256, MaxInboxBytes: 4 << 20, MaxMessageBytes: 256 << 10,
	}})
}

// Tools returns the messaging tools and directory for a Code agent.
func Tools(list func() []api.ProjectAgent) []tool.Tool {
	return []tool.Tool{Tool{List: list}, messagingtools.Publish{}, messagingtools.Subscribe{}, messagingtools.Unsubscribe{}, messagingtools.ListQueues{}, messagingtools.PeekMessages{}, messagingtools.DeleteQueue{}}
}

// Snapshot lists addressable agents and their inboxes.
func Snapshot(sessions []*sdk.Session) []api.ProjectAgent {
	out := make([]api.ProjectAgent, 0)
	for _, session := range sessions {
		for _, info := range session.Agents() {
			agent, ok := session.Agent(info.ID)
			if !ok || agent.Closed() {
				continue
			}
			inbox := agent.Inbox()
			if inbox == "" {
				continue
			}
			residency := "loaded"
			if info.Hibernated {
				residency = "hibernated"
			}
			out = append(out, api.ProjectAgent{
				ID: info.ID, SessionID: info.SessionID, ParentID: info.ParentID,
				Name: info.Name, Description: info.Description, Status: string(info.Status),
				Residency: residency, ResidencyError: info.ResidencyError, Inbox: string(inbox),
			})
		}
	}
	slices.SortFunc(out, func(a, b api.ProjectAgent) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Tool lists the host-supplied directory or the invoking agent's own session.
type Tool struct {
	List  func() []api.ProjectAgent
	agent *sdk.Session
}

func (t Tool) BindAgent(agent *sdk.Session) tool.Tool {
	t.agent = agent
	return t
}

func (t Tool) Definition() tool.Definition {
	return tool.Definition{
		Name: "list_agents", Description: "List project agents and their inbox addresses.",
		Parameters:   map[string]any{"type": "object", "additionalProperties": false},
		OutputSchema: map[string]any{"type": "object"},
	}
}

func (t Tool) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	if err := ctx.Err(); err != nil {
		return tool.Result{}, err
	}
	if err := tool.DecodeArguments(raw, &struct{}{}); err != nil {
		return tool.Result{}, err
	}
	var agents []api.ProjectAgent
	if t.List != nil {
		agents = t.List()
	} else if t.agent != nil {
		agents = Snapshot([]*sdk.Session{t.agent.Root()})
	}
	data, err := json.Marshal(struct {
		Agents []api.ProjectAgent `json:"agents"`
	}{Agents: agents})
	return tool.Result{Data: data}, err
}
