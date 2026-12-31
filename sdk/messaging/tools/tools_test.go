package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	messagingtools "github.com/tfukaza/zenloop/sdk/messaging/tools"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type toolModel struct {
	mu     sync.Mutex
	names  []string
	call   model.ToolCall
	result model.ToolResult
	issued bool
}

func (*toolModel) ModelID() string { return "scripted-messaging" }
func (m *toolModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for _, d := range r.Tools().All() {
		names = append(names, d.Name())
	}
	sort.Strings(names)
	if !reflect.DeepEqual(names, m.names) {
		return model.Response{}, fmt.Errorf("advertised tools %v, want %v", names, m.names)
	}
	if m.call.Name() == "" {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "no tools"}), StopReason: model.Complete}, nil
	}
	if !m.issued {
		m.issued = true
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{m.call}}), StopReason: model.ToolCalls}, nil
	}
	messages := r.Messages()
	at := messages.Len() - 1
	for at > 1 && messages.At(at).Role() == model.Developer {
		at--
	}
	last := messages.At(at)
	assistant := messages.At(at - 1)
	if assistant.ToolCalls().Len() != 1 || assistant.ToolCalls().At(0).ProviderID() != m.call.ID() || last.ToolResults().Len() != 1 || last.ToolResults().At(0).CallID() != assistant.ToolCalls().At(0).ID() {
		return model.Response{}, errors.New("expected exactly one matching tool result")
	}
	m.result = last.ToolResults().At(0)
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
}

func newBroker(t *testing.T, callbacks messaging.Callbacks) messaging.Broker {
	t.Helper()
	b, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 8, MaxChannels: 8, MaxPendingMessages: 16, MaxPendingBytes: 4096, MaxInboxMessages: 4, MaxInboxBytes: 1024, MaxMessageBytes: 256}, Callbacks: callbacks})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return b
}

func newSession(t *testing.T, b messaging.Broker, selected ...tool.Tool) (*sdk.Session, *toolModel) {
	t.Helper()
	m := &toolModel{}
	for _, item := range selected {
		m.names = append(m.names, item.Definition().Name)
	}
	sort.Strings(m.names)
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: selected, Callbacks: sdk.AgentCallbacks{ShouldDeliver: func(sdk.DeliveryContext) (bool, error) { return false, nil }}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: b, WorkQueue: sdk.WorkQueueConfig{DisableIdleWakeup: true, Limits: sdk.WorkQueueLimits{MaxMessages: 4, MaxBytes: 1024}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return s, m
}

func invoke(t *testing.T, s *sdk.Session, m *toolModel, name string, args any) model.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.call = model.NewToolCall(model.ToolCallInput{ID: "call", Name: name, Arguments: raw})
	m.issued = false
	m.mu.Unlock()
	err = s.Start("execute next scripted call")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err = s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.result
}

func decode(t *testing.T, result model.ToolResult, dst any) {
	t.Helper()
	if result.HasError() {
		t.Fatalf("tool error: %s", result.Error().Message)
	}
	if err := result.Data().Decode(dst); err != nil {
		t.Fatalf("result %s: %v", result.Data(), err)
	}
}

func TestSelectedToolsBindSharedRecipeToActualCaller(t *testing.T) {
	b := newBroker(t, messaging.Callbacks{})
	shared := []tool.Tool{messagingtools.SendDM{}}
	a, am := newSession(t, b, shared...)
	c, cm := newSession(t, b, shared...)
	receiver, _ := newSession(t, b)
	var ids []messaging.MessageID
	for _, sender := range []struct {
		s    *sdk.Session
		m    *toolModel
		body string
	}{{a, am, "first"}, {c, cm, "second"}} {
		result := invoke(t, sender.s, sender.m, "send_dm", map[string]any{"agent_id": receiver.ID(), "body": sender.body})
		var receipt struct {
			MessageID  string `json:"message_id"`
			Recipients int    `json:"recipients"`
		}
		decode(t, result, &receipt)
		if receipt.MessageID == "" || receipt.Recipients != 1 {
			t.Fatalf("receipt %+v", receipt)
		}
		ids = append(ids, messaging.MessageID(receipt.MessageID))
	}
	pending, err := receiver.PeekMessages(t.Context(), messaging.ReadOptions{MaxMessages: 4, MaxBytes: 1024})
	if err != nil || len(pending) != 2 || pending[0].ID != ids[0] || pending[1].ID != ids[1] || pending[0].From != a.ID() || pending[1].From != c.ID() || pending[0].Body != "first" || pending[1].Body != "second" {
		t.Fatalf("caller binding: %+v %v", pending, err)
	}
	if receiver.History().Len() != 0 || receiver.Snapshot().State != sdk.AgentUnassigned {
		t.Fatal("receipt unexpectedly processed messages")
	}
}

func TestBrokerBindingExposesNoToolsByItself(t *testing.T) {
	b := newBroker(t, messaging.Callbacks{})
	s, _ := newSession(t, b)
	err := s.Start("complete without any selected messaging tools")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err = s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMessagingSchemasRejectExtraCapabilities(t *testing.T) {
	selected := []tool.Tool{messagingtools.SendDM{}, messagingtools.Publish{}, messagingtools.CreateChannel{}, messagingtools.Subscribe{}, messagingtools.Unsubscribe{}, messagingtools.ListChannels{}, messagingtools.PeekMessages{}, messagingtools.DeleteChannel{}}
	registry, err := tool.NewRegistry(selected)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, args string }{
		{"send_dm", `{"agent_id":"a","body":"hi","sender":"other"}`},
		{"send_dm", `{"agent_id":"a","body":"hi","from":"other"}`},
		{"publish", `{"queue":"q","body":"hi"}`},
		{"publish", `{"channel_id":"q","body":"hi","urgency":"fast"}`},
		{"subscribe", `{}`},
		{"subscribe", `{"name":"team","allow_create":true}`},
		{"subscribe", `{"name":"team","echo":"yes"}`},
		{"peek_messages", `{"max_messages":1,"max_bytes":10,"queue":"other"}`},
		{"peek_messages", `{"max_messages":1,"max_bytes":10,"wait":true}`},
		{"peek_messages", `{"max_messages":0,"max_bytes":10}`},
		{"delete_channel", `{"channel_id":"q","discard":"yes"}`},
		{"delete_channel", `{"queue":"q"}`},
		{"delete_channel", `{"channel_id":"q","queue":"q"}`},
		{"delete_channel", `{}`},
		{"unsubscribe", `{"queue":"q"}`},
		{"unsubscribe", `{"channel_id":"q","queue":"q"}`},
		{"unsubscribe", `{}`},
		{"list_channels", `{} {}`},
	} {
		t.Run(tc.name+tc.args, func(t *testing.T) {
			if err := registry.ValidateCall(model.NewToolCall(model.ToolCallInput{Name: tc.name, Arguments: json.RawMessage(tc.args)})); err == nil {
				t.Fatal("accepted unsupported arguments")
			}
		})
	}
	for _, item := range selected {
		for _, mode := range []tool.ExecutionMode{tool.BackgroundOnly, tool.ModelChoice} {
			if _, err := tool.WithExecution(item, tool.ExecutionOptions{Mode: mode}); err == nil {
				t.Fatalf("%s allowed background mode %v", item.Definition().Name, mode)
			}
		}
	}
}

func TestChannelToolsUseAgentPolicyAndExplicitDiscard(t *testing.T) {
	b := newBroker(t, messaging.Callbacks{})
	all := []tool.Tool{messagingtools.Publish{}, messagingtools.CreateChannel{}, messagingtools.Subscribe{}, messagingtools.Unsubscribe{}, messagingtools.ListChannels{}, messagingtools.PeekMessages{}, messagingtools.DeleteChannel{}}
	owner, om := newSession(t, b, all...)
	member, mm := newSession(t, b, all...)
	var created struct {
		ChannelID messaging.QueueID `json:"channel_id"`
	}
	decode(t, invoke(t, owner, om, "create_channel", map[string]any{"name": "team"}), &created)
	var joined struct {
		ChannelID messaging.QueueID `json:"channel_id"`
	}
	decode(t, invoke(t, member, mm, "subscribe", map[string]any{"name": "team"}), &joined)
	if created.ChannelID == "" || created.ChannelID != joined.ChannelID {
		t.Fatal("subscriptions did not share channel")
	}
	var listing struct {
		Channels []struct {
			ID          messaging.QueueID `json:"id"`
			OwnerID     string            `json:"owner_id"`
			Subscribers int               `json:"subscribers"`
		} `json:"channels"`
	}
	decode(t, invoke(t, member, mm, "list_channels", map[string]any{}), &listing)
	if len(listing.Channels) != 1 || listing.Channels[0].ID != created.ChannelID || listing.Channels[0].OwnerID != owner.ID() || listing.Channels[0].Subscribers != 2 {
		t.Fatalf("listing %+v", listing)
	}
	var receipt struct {
		MessageID  messaging.MessageID `json:"message_id"`
		Recipients int                 `json:"recipients"`
	}
	decode(t, invoke(t, owner, om, "publish", map[string]any{"channel_id": created.ChannelID, "body": "broadcast"}), &receipt)
	if receipt.Recipients != 1 {
		t.Fatalf("unexpected recipients %d", receipt.Recipients)
	}
	for range 2 {
		var peek struct {
			Messages []struct {
				ID   messaging.MessageID `json:"id"`
				From string              `json:"from"`
				Body string              `json:"body"`
			} `json:"messages"`
		}
		decode(t, invoke(t, member, mm, "peek_messages", map[string]any{"max_messages": 4, "max_bytes": 1024}), &peek)
		if len(peek.Messages) != 1 || peek.Messages[0].ID != receipt.MessageID || peek.Messages[0].From != owner.ID() || peek.Messages[0].Body != "broadcast" {
			t.Fatalf("peek %+v", peek)
		}
	}
	for _, tc := range []struct {
		s    *sdk.Session
		m    *toolModel
		want error
	}{{member, mm, messaging.ErrDenied}, {owner, om, messaging.ErrNotEmpty}} {
		result := invoke(t, tc.s, tc.m, "delete_channel", map[string]any{"channel_id": created.ChannelID})
		if result.HasError() == false || !strings.Contains(result.Error().Message, tc.want.Error()) {
			t.Fatalf("delete result %+v", result)
		}
	}
	var ok struct {
		OK bool `json:"ok"`
	}
	decode(t, invoke(t, member, mm, "unsubscribe", map[string]any{"channel_id": created.ChannelID}), &ok)
	if !ok.OK {
		t.Fatal("unsubscribe not confirmed")
	}
	pending, err := member.PeekMessages(t.Context(), messaging.ReadOptions{MaxMessages: 4, MaxBytes: 1024})
	if err != nil || len(pending) != 0 {
		t.Fatalf("unsubscribe retained unread messages: %+v %v", pending, err)
	}
	decode(t, invoke(t, owner, om, "delete_channel", map[string]any{"channel_id": created.ChannelID}), &ok)
	decode(t, invoke(t, owner, om, "list_channels", map[string]any{}), &listing)
	if len(listing.Channels) != 0 {
		t.Fatalf("deleted channel remains listed: %+v", listing)
	}
	decode(t, invoke(t, member, mm, "create_channel", map[string]any{"name": "team"}), &created)
	decode(t, invoke(t, owner, om, "publish", map[string]any{"channel_id": created.ChannelID, "body": "discard me"}), &receipt)
	decode(t, invoke(t, member, mm, "delete_channel", map[string]any{"channel_id": created.ChannelID, "discard": true}), &ok)
	result := invoke(t, member, mm, "delete_channel", map[string]any{"channel_id": member.Inbox(), "discard": true})
	if result.HasError() == false {
		t.Fatal("tool deleted private inbox")
	}
}

func TestCreateChannelIsExplicitAndAuthorized(t *testing.T) {
	b := newBroker(t, messaging.Callbacks{Authorize: func(op messaging.OperationContext) error {
		if op.Operation == messaging.CreateChannelOperation && op.Channel.Name == "reserved" {
			return messaging.ErrDenied
		}
		return messaging.DefaultAuthorize(op)
	}})
	member, mm := newSession(t, b, messagingtools.Subscribe{})
	host, hm := newSession(t, b, messagingtools.CreateChannel{})
	rejected := invoke(t, member, mm, "subscribe", map[string]any{"name": "typo"})
	if !rejected.HasError() || !strings.Contains(rejected.Error().Message, messaging.ErrUnknownChannel.Error()) {
		t.Fatalf("missing channel was accepted: %+v", rejected)
	}
	rejected = invoke(t, host, hm, "create_channel", map[string]any{"name": "reserved"})
	if !rejected.HasError() || !strings.Contains(rejected.Error().Message, messaging.ErrDenied.Error()) {
		t.Fatalf("creation bypassed broker policy: %+v", rejected)
	}
	if queues, err := b.Channels(t.Context()); err != nil || len(queues) != 0 {
		t.Fatalf("rejected subscriptions created channels: %+v %v", queues, err)
	}
	var created, joined struct {
		ChannelID messaging.QueueID `json:"channel_id"`
	}
	decode(t, invoke(t, host, hm, "create_channel", map[string]any{"name": "review"}), &created)
	decode(t, invoke(t, member, mm, "subscribe", map[string]any{"name": "review"}), &joined)
	if created.ChannelID == "" || joined.ChannelID != created.ChannelID {
		t.Fatalf("join did not return the created channel: %+v / %+v", created, joined)
	}
}

func TestPublishRejectsDirectDestinations(t *testing.T) {
	b := newBroker(t, messaging.Callbacks{})
	sender, sm := newSession(t, b, messagingtools.Publish{})
	recipient, _ := newSession(t, b)
	subscriber, _ := newSession(t, b)
	channel, err := subscriber.CreateChannel(t.Context(), "review", messaging.ChannelOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{
		{"body": "invalid"},
		{"body": "invalid", "agent_id": recipient.ID(), "channel_id": channel},
		{"body": "invalid", "agent_id": recipient.ID()},
		{"body": "invalid", "queue": recipient.Inbox()},
		{"body": "invalid", "agent_id": recipient.Inbox()},
	} {
		result := invoke(t, sender, sm, "publish", args)
		if !result.HasError() {
			t.Fatalf("invalid publish succeeded: %+v", args)
		}
	}
	for _, to := range []*sdk.Session{recipient, subscriber} {
		if pending, err := to.PeekMessages(t.Context(), messaging.ReadOptions{MaxMessages: 4, MaxBytes: 1024}); err != nil || len(pending) != 0 {
			t.Fatalf("invalid publish delivered a message: %+v %v", pending, err)
		}
	}
}

func TestToolCapacityBoundsAndRecoverableErrors(t *testing.T) {
	b := newBroker(t, messaging.Callbacks{})
	s, m := newSession(t, b, messagingtools.SendDM{}, messagingtools.PeekMessages{})
	receiver, _ := newSession(t, b)
	for range 4 {
		var receipt map[string]any
		decode(t, invoke(t, s, m, "send_dm", map[string]any{"agent_id": receiver.ID(), "body": "keep"}), &receipt)
	}
	for _, tc := range []struct {
		args map[string]any
		want error
	}{
		{map[string]any{"agent_id": receiver.ID(), "body": "overflow"}, messaging.ErrFull},
		{map[string]any{"agent_id": receiver.ID(), "body": strings.Repeat("x", 257)}, messaging.ErrTooLarge},
	} {
		result := invoke(t, s, m, "send_dm", tc.args)
		if result.HasError() == false || !strings.Contains(result.Error().Message, tc.want.Error()) {
			t.Fatalf("result %+v, want %v", result, tc.want)
		}
	}
	result := invoke(t, s, m, "peek_messages", map[string]any{"max_messages": 5, "max_bytes": 1024})
	if result.HasError() == false || !strings.Contains(result.Error().Message, messaging.ErrInvalidArgument.Error()) {
		t.Fatalf("over-budget peek %+v", result)
	}
	result = invoke(t, s, m, "peek_messages", map[string]any{"max_messages": 4, "max_bytes": 1025})
	if result.HasError() == false || !strings.Contains(result.Error().Message, messaging.ErrInvalidArgument.Error()) {
		t.Fatalf("over-byte-budget peek %+v", result)
	}
	pending, err := receiver.PeekMessages(t.Context(), messaging.ReadOptions{MaxMessages: 4, MaxBytes: 1024})
	if err != nil || len(pending) != 4 {
		t.Fatalf("overflow changed originals: %+v %v", pending, err)
	}
}

func TestMessagingToolsDoNotBypassAgentAuthorization(t *testing.T) {
	denied := errors.New("application rejects channel inspection")
	b := newBroker(t, messaging.Callbacks{Authorize: func(ctx messaging.OperationContext) error {
		if ctx.Operation == messaging.ListChannelsOperation {
			return denied
		}
		return messaging.DefaultAuthorize(ctx)
	}})
	s, m := newSession(t, b, messagingtools.ListChannels{})
	if _, err := s.CreateChannel(t.Context(), "private", messaging.ChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	result := invoke(t, s, m, "list_channels", map[string]any{})
	if result.HasError() == false || !strings.Contains(result.Error().Message, denied.Error()) {
		t.Fatalf("agent policy bypassed: %+v", result)
	}
}
