// Package brokerwire defines ZenLoop Code Message Broker's private, versioned local protocol.
// Bodies use byte strings so JSON preserves non-UTF-8 message content exactly.
package brokerwire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

// MaxSequence fits exactly in Lua's numeric representation. It never wraps.
const MaxSequence = uint64(1<<53 - 1)

// ProtocolVersion selects the protocol and its durable request fingerprints.
const ProtocolVersion = 1

const routePrefix = "/v1"

const (
	OpenPath      = routePrefix + "/open"
	OperationPath = routePrefix + "/op"
	HeartbeatPath = routePrefix + "/heartbeat"
	EventsPath    = routePrefix + "/events"
	Expired       = "expired"
	Unavailable   = "unavailable"
	Stale         = "stale"
	CallbackError = "callback"
)

// Outgoing preserves arbitrary body bytes on the wire.
type Outgoing struct {
	Body    []byte
	Urgency messaging.Urgency
}

// Message is the byte-preserving wire projection of a queued message.
type Message struct {
	ID      messaging.MessageID
	From    []byte
	Queue   messaging.QueueID
	Body    []byte
	Urgency messaging.Urgency
}

// DeleteOptions defines the deletion payload used in durable request fingerprints.
type DeleteOptions struct {
	Discard bool
}

// Request carries one operation. ResolveOnly is excluded from its fingerprint.
// Agent operations bind AgentID to its registration's Inbox identity.
// Publication sets RecipientID for a direct message or Queue for a channel.
type Request struct {
	Protocol     int                       `json:",omitempty"`
	Namespace    string                    `json:",omitempty"`
	Client       string                    `json:",omitempty"`
	Secret       string                    `json:",omitempty"`
	Sequence     uint64                    `json:",omitempty"`
	ResolveOnly  bool                      `json:",omitempty"`
	ReserveCount int                       `json:",omitempty"`
	Kind         string                    `json:",omitempty"`
	AgentID      []byte                    `json:",omitempty"`
	Inbox        messaging.QueueID         `json:",omitempty"`
	RecipientID  []byte                    `json:",omitempty"`
	Queue        messaging.QueueID         `json:",omitempty"`
	Outgoing     Outgoing                  `json:",omitempty"`
	Read         messaging.ReadOptions     `json:",omitempty"`
	Token        string                    `json:",omitempty"`
	Failure      string                    `json:",omitempty"`
	Name         string                    `json:",omitempty"`
	Options      *messaging.ChannelOptions `json:",omitempty"`
	Delete       *DeleteOptions            `json:",omitempty"`
}

// QueueInfo preserves owner identity bytes in channel snapshots.
type QueueInfo struct {
	ID          messaging.QueueID
	Name        string
	OwnerID     []byte
	Urgency     messaging.Urgency
	Echo        bool
	Subscribers int
	Closing     bool
}

// Channels returns independently mutable SDK channel snapshots.
func Channels(in []QueueInfo) []messaging.ChannelInfo {
	if len(in) == 0 {
		return nil
	}
	out := make([]messaging.ChannelInfo, len(in))
	for i, q := range in {
		out[i] = messaging.ChannelInfo{ID: q.ID, Name: q.Name, OwnerID: string(q.OwnerID), Urgency: q.Urgency, Echo: q.Echo, Subscribers: q.Subscribers, Closing: q.Closing}
	}
	return out
}

// DecodeRequest strictly reads one request, preserving arbitrary identity bytes.
func DecodeRequest(reader io.Reader) (Request, error) {
	var r Request
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&r); err != nil {
		return r, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return r, fmt.Errorf("request must contain exactly one JSON value")
	}
	return r, nil
}

// Response holds a durable result, or the initial connection's advertised bounds.
// Timing values are time.Duration nanoseconds. MaxFrameBytes bounds encoded JSON.
type Response struct {
	IDs               []string          `json:",omitempty"`
	Protocol          int               `json:",omitempty"`
	Code              string            `json:",omitempty"`
	Detail            string            `json:",omitempty"`
	Client            string            `json:",omitempty"`
	Secret            string            `json:",omitempty"`
	Inbox             messaging.QueueID `json:",omitempty"`
	Receipt           messaging.Receipt `json:",omitempty"`
	Messages          []Message         `json:",omitempty"`
	Count             int               `json:",omitempty"`
	HeartbeatInterval int64             `json:",omitempty"`
	LeaseDuration     int64             `json:",omitempty"`
	MaxFrameBytes     int64             `json:",omitempty"`
	MaxMessageBytes   int               `json:",omitempty"`
	Queue             messaging.QueueID `json:",omitempty"`
	Queues            []QueueInfo       `json:",omitempty"`
	Pending           bool              `json:",omitempty"`
}

// Notification coalesces arrivals. Ready precedes all notifications on a stream.
// An empty Inbox after Ready requests a rescan of all local registrations.
type Notification struct {
	Lifecycle bool              `json:",omitempty"`
	Ready     bool              `json:",omitempty"`
	Inbox     messaging.QueueID `json:",omitempty"`
	Code      string            `json:",omitempty"`
}

var errorCodes = []struct {
	code string
	err  error
}{
	{"closed", messaging.ErrClosed}, {"unregistered", messaging.ErrUnregistered},
	{"duplicate", messaging.ErrDuplicateAgent}, {"unknown_queue", messaging.ErrUnknownChannel},
	{"busy", messaging.ErrBusy}, {"full", messaging.ErrFull}, {"too_large", messaging.ErrTooLarge},
	{"batch_small", messaging.ErrBatchTooSmall}, {"invalid", messaging.ErrInvalidArgument},
	{"denied", messaging.ErrDenied}, {"unsupported", messaging.ErrUnsupported},
	{"conflict", messaging.ErrConflict}, {"no_recipients", messaging.ErrNoRecipients},
	{"not_empty", messaging.ErrNotEmpty}, {"queue_closing", messaging.ErrChannelClosing},
	{"canceled", context.Canceled}, {"deadline", context.DeadlineExceeded},
}

// Failure maps standard errors to stable wire codes; custom identity stays local.
func Failure(err error) Response {
	if err == nil {
		return Response{}
	}
	for _, e := range errorCodes {
		if errors.Is(err, e.err) {
			return Response{Code: e.code, Detail: err.Error()}
		}
	}
	return Response{Code: CallbackError, Detail: err.Error()}
}

// Error restores standard error identity. Expired and Stale are handled by clients.
func (r Response) Error() error {
	if r.Code == "" {
		return nil
	}
	for _, e := range errorCodes {
		if e.code == r.Code {
			return fmt.Errorf("broker: %s: %w", r.Detail, e.err)
		}
	}
	return fmt.Errorf("broker %s: %s", r.Code, r.Detail)
}

// Messages converts owned wire projections into independently mutable SDK values.
func Messages(ms []Message) []messaging.Message {
	if len(ms) == 0 {
		return nil
	}
	out := make([]messaging.Message, len(ms))
	for i, m := range ms {
		out[i] = messaging.Message{ID: m.ID, From: string(m.From), Queue: m.Queue, Body: string(m.Body), Urgency: m.Urgency}
	}
	return out
}
