// Command messaging-agent connects two SDK sessions to one embedded broker. Scripted
// local models call the messaging tools, and the host inserts pending input into
// the receiver's history before its task. It needs no credentials or network.
// Queue design credits: https://github.com/Kaleado/nqueue and
// https://github.com/Kaleado/nchat.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	messagingtools "github.com/tfukaza/zenloop/sdk/messaging/tools"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) (err error) {
	broker, err := embedded.New(ctx, messaging.Config{
		Limits: messaging.Limits{MaxAgents: 2, MaxChannels: 2, MaxPendingMessages: 16, MaxPendingBytes: 16 << 10, MaxInboxMessages: 8, MaxInboxBytes: 8 << 10, MaxMessageBytes: 1024},
		Callbacks: messaging.Callbacks{Authorize: func(c messaging.OperationContext) error {
			return messaging.DefaultAuthorize(c)
		}},
	})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeOwned(broker)) }()
	var formatted atomic.Int32
	delivery := sdk.DeliveryConfig{DisableIdleWakeup: true}
	callbacks := sdk.AgentCallbacks{
		ShouldDeliver: sdk.DefaultShouldDeliver,
		ShouldWake:    sdk.DefaultShouldWake,
		FormatDelivery: func(c sdk.DeliveryContext) (string, error) {
			formatted.Add(1)
			return sdk.DefaultFormatDelivery(c)
		},
	}
	var receiver *sdk.Session
	var channel messaging.QueueID
	leaderModel := &scriptedModel{names: []string{"publish", "send_dm", "subscribe"}}
	leaderModel.steps = []func(model.Request) (model.Response, error){
		func(model.Request) (model.Response, error) {
			return call("join", "subscribe", map[string]any{"name": "team"})
		},
		func(r model.Request) (model.Response, error) {
			data, err := result(r, "join")
			if err != nil {
				return model.Response{}, err
			}
			var joined struct {
				ChannelID messaging.QueueID `json:"channel_id"`
			}
			if err = json.Unmarshal(data, &joined); err != nil || joined.ChannelID != channel {
				return model.Response{}, fmt.Errorf("unexpected channel result: %s", data)
			}
			return call("direct", "send_dm", map[string]any{"agent_id": receiver.ID(), "body": "Review the implementation."})
		},
		func(r model.Request) (model.Response, error) {
			if err := checkReceipt(r, "direct"); err != nil {
				return model.Response{}, err
			}
			return call("broadcast", "publish", map[string]any{"channel_id": channel, "body": "Team review has started."})
		},
		func(r model.Request) (model.Response, error) {
			if err := checkReceipt(r, "broadcast"); err != nil {
				return model.Response{}, err
			}
			return completed("Published one direct message and one channel message."), nil
		},
	}
	leader, err := sdk.NewSession(ctx, &sdk.Agent{Name: "lead", Parameters: agentctx.AgentParameters{Model: leaderModel}, Tools: []tool.Tool{messagingtools.Subscribe{}, messagingtools.SendDM{}, messagingtools.Publish{}}, Callbacks: callbacks}, sdk.SessionConfig{Delivery: delivery, Messaging: broker})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeOwned(leader)) }()
	receiverModel := &scriptedModel{names: []string{"peek_messages"}}
	receiverModel.steps = []func(model.Request) (model.Response, error){
		func(r model.Request) (model.Response, error) {
			var history strings.Builder
			for _, m := range r.Messages().All() {
				history.WriteString(m.Text())
			}
			if !strings.Contains(history.String(), "Review the implementation.") || !strings.Contains(history.String(), "Team review has started.") {
				return model.Response{}, errors.New("received input missing from actual model request")
			}
			return call("inspect", "peek_messages", map[string]any{"max_messages": 8, "max_bytes": 8192})
		},
		func(r model.Request) (model.Response, error) {
			data, err := result(r, "inspect")
			if err != nil {
				return model.Response{}, err
			}
			var pending struct {
				Messages []json.RawMessage `json:"messages"`
			}
			if err = json.Unmarshal(data, &pending); err != nil || len(pending.Messages) != 0 {
				return model.Response{}, fmt.Errorf("messages were not consumed after history insertion: %s", data)
			}
			return completed("Both messages are retained; the inbox is empty."), nil
		},
	}
	receiver, err = sdk.NewSession(ctx, &sdk.Agent{Name: "reviewer", Parameters: agentctx.AgentParameters{Model: receiverModel}, Tools: []tool.Tool{messagingtools.PeekMessages{}}, Callbacks: callbacks}, sdk.SessionConfig{Delivery: delivery, Messaging: broker})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeOwned(receiver)) }()
	channel, err = receiver.CreateChannel(ctx, "team", messaging.ChannelOptions{})
	if err != nil {
		return err
	}
	err = leader.Start("Publish the direct and channel review messages.")
	if err != nil {
		return err
	}
	answer, err := leader.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(answer.Text)
	pending, err := receiver.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: 8, MaxBytes: 8192})
	if err != nil {
		return err
	}
	if len(pending) != 2 || pending[0].From != leader.ID() || pending[1].From != leader.ID() {
		return errors.New("unexpected pending messages or sender attribution")
	}
	count, err := receiver.DeliverPending(ctx)
	if err != nil {
		return err
	}
	if count != 2 || receiver.Snapshot().Status != sdk.AgentUnassigned {
		return errors.New("manual delivery did not insert two messages without inference")
	}
	fmt.Printf("Inserted %d messages without starting a model task.\n", count)
	err = receiver.Start("Check the delivered review requests.")
	if err != nil {
		return err
	}
	answer, err = receiver.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(answer.Text)
	fmt.Printf("Custom formatter delegated to the default %d time(s).\n", formatted.Load())
	return nil
}

type scriptedModel struct {
	mu    sync.Mutex
	names []string
	steps []func(model.Request) (model.Response, error)
	next  int
}

func (*scriptedModel) ModelID() string { return "local-scripted-example" }
func (m *scriptedModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for _, definition := range r.Tools().All() {
		names = append(names, definition.Name())
	}
	sort.Strings(names)
	if strings.Join(names, ",") != strings.Join(m.names, ",") {
		return model.Response{}, fmt.Errorf("unexpected tool selection: %v", names)
	}
	if m.next >= len(m.steps) {
		return model.Response{}, errors.New("unexpected extra model request")
	}
	step := m.steps[m.next]
	m.next++
	return step(r)
}

func call(id, name string, args any) (model.Response, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return model.Response{}, err
	}
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: raw})}}), StopReason: model.ToolCalls}, nil
}
func completed(text string) model.Response {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: text}), StopReason: model.Complete}
}
func result(r model.Request, id string) (json.RawMessage, error) {
	if r.Messages().Len() < 2 {
		return nil, fmt.Errorf("expected tool result %q", id)
	}
	last := r.Messages().At(r.Messages().Len() - 1)
	calls := r.Messages().At(r.Messages().Len() - 2).ToolCalls()
	if calls.Len() != 1 || calls.At(0).ProviderID() != id ||
		last.ToolResults().Len() != 1 || last.ToolResults().At(0).CallID() != calls.At(0).ID() {
		return nil, fmt.Errorf("expected tool result %q", id)
	}
	if last.ToolResults().At(0).HasError() {
		return nil, fmt.Errorf("tool %s: %s", id, last.ToolResults().At(0).Error().Message)
	}
	return json.RawMessage(last.ToolResults().At(0).Data().String()), nil
}
func checkReceipt(r model.Request, id string) error {
	data, err := result(r, id)
	if err != nil {
		return err
	}
	var receipt struct {
		MessageID  string `json:"message_id"`
		Recipients int    `json:"recipients"`
	}
	if err = json.Unmarshal(data, &receipt); err != nil {
		return err
	}
	if receipt.MessageID == "" || receipt.Recipients != 1 {
		return fmt.Errorf("unexpected admission receipt: %s", data)
	}
	return nil
}

func closeOwned(owner interface{ Close(context.Context) error }) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return owner.Close(ctx)
}
