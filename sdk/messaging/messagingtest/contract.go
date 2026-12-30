// Package messagingtest checks implementations of the messaging contracts.
package messagingtest

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

// Backend is one fresh broker started by a [Factory].
type Backend struct {
	// Broker is the primary handle to the broker.
	Broker messaging.Broker
	// Connect is required. It opens another handle that shares Broker's state;
	// a backend without separate client handles may return Broker itself.
	Connect func() messaging.Broker
}

// Factory starts a fresh broker with the requested configuration. It owns
// cleanup for the broker and every handle that Connect opens.
type Factory func(*testing.T, messaging.Config) Backend

// Run exercises transport-independent messaging behavior. Each case calls
// newBackend for a fresh broker.
func Run(t *testing.T, newBackend Factory) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T, Factory)
	}{
		{"lifetime", lifetime},
		{"quota", directInboxQuotaContract},
		{"directInboxContract", directInboxContract},
		{"directInboxReservationContract", directInboxReservationContract},
		{"waitHasIndependentNotificationConsumer", waitHasIndependentNotificationConsumer},
		{"agentIdentityPreservesBytes", agentIdentityPreservesBytes},
		{"readByteBudgetContract", readByteBudgetContract},
		{"emptyReadsPreserveNormalMessages", emptyReadsPreserveNormalMessages},
		{"existingChannel", existingChannel},
		{"joinExistingDoesNotRecreateDeletedChannel", joinExistingDoesNotRecreateDeletedChannel},
		{"channelAuthorization", channelAuthorization},
		{"channelContract", channelContract},
		{"channelDefaultsLimitsAndEcho", channelDefaultsLimitsAndEcho},
		{"channelQuotaAtomicity", channelQuotaAtomicity},
		{"channelOwnershipPolicyAndByteIdentity", channelOwnershipPolicyAndByteIdentity},
		{"concurrentChannelSettingsChooseOneWinner", concurrentChannelSettingsChooseOneWinner},
		{"channelDeleteFenceAndFIFOContract", channelDeleteFenceAndFIFOContract},
		{"channelDeleteRollbackContract", channelDeleteRollbackContract},
		{"channelUnsubscribeReservationContract", channelUnsubscribeReservationContract},
		{"immediateUnreadDeleteReopensChannel", immediateUnreadDeleteReopensChannel},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.run(t, newBackend) })
	}
}

func lifetime(t *testing.T, newBackend Factory) {
	b := newBackend(t, queueConfig()).Broker
	ids, err := b.ReserveIDs(t.Context(), 2)
	if err != nil || len(ids) != 2 || ids[0] == "" || ids[1] == "" || ids[0] == ids[1] {
		t.Fatalf("reserved identities: %v, %v", ids, err)
	}
	first := registered(t, b, "first")
	notifications := first.Notifications()
	if err := b.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	open := true
	for open {
		select {
		case _, open = <-notifications:
		case <-timeout.C:
			t.Fatal("broker close left notifications open")
		}
	}

	if _, err := first.Send(t.Context(), first.ID(), messaging.Outgoing{Body: "closed"}); !errors.Is(err, messaging.ErrClosed) {
		t.Fatalf("publish after close: %v", err)
	}
}

func queueConfig() messaging.Config {
	return messaging.Config{Limits: messaging.Limits{MaxAgents: 16, MaxChannels: 8, MaxPendingMessages: 128, MaxPendingBytes: 1 << 20, MaxInboxMessages: 64, MaxInboxBytes: 1 << 19, MaxMessageBytes: 1 << 16}}
}

func readOptions() messaging.ReadOptions {
	return messaging.ReadOptions{MaxMessages: 64, MaxBytes: 1 << 20}
}

func registered(t *testing.T, b messaging.Broker, id string) messaging.Agent {
	t.Helper()
	a, err := b.Register(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID() != id || a.Inbox() == "" {
		t.Fatalf("bad registration: %q %q", a.ID(), a.Inbox())
	}
	return a
}

func sent(t *testing.T, a messaging.Agent, to string, body string, urgency messaging.Urgency) messaging.Receipt {
	t.Helper()
	r, err := a.Send(t.Context(), to, messaging.Outgoing{Body: body, Urgency: urgency})
	if err != nil {
		t.Fatal(err)
	}
	if r.MessageID == "" || r.Queue == "" || r.Recipients != 1 {
		t.Fatalf("bad receipt: %+v", r)
	}
	return r
}

func pending(t *testing.T, a messaging.Agent) []messaging.Message {
	t.Helper()
	ms, err := a.Peek(t.Context(), readOptions())
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

func await(t *testing.T, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(8 * time.Second):
		t.Fatal("operation did not reach synchronization gate")
	}
}

func doneError(t *testing.T, c <-chan error) error {
	t.Helper()
	select {
	case err := <-c:
		return err
	case <-time.After(8 * time.Second):
		t.Fatal("operation did not finish")
		return nil
	}
}

func unblock(t *testing.T) (chan struct{}, func()) {
	t.Helper()
	c := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(c) }) }
	t.Cleanup(release)
	return c, release
}
