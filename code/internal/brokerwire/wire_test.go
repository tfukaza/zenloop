package brokerwire_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	wire "github.com/tfukaza/zenloop/code/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func TestByteExactProjections(t *testing.T) {
	id := string([]byte{0xff, 0, 0xc0})
	q := wire.Request{Kind: "publish", AgentID: []byte(id), Outgoing: wire.Outgoing{Body: []byte(id)}}
	data, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	var decoded wire.Request
	if err = json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(q, decoded) {
		t.Fatalf("request bytes changed: %#v", decoded)
	}
	m := wire.Message{From: []byte(id), Body: []byte(id)}
	data, err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var message wire.Message
	if err = json.Unmarshal(data, &message); err != nil {
		t.Fatal(err)
	}
	got := wire.Messages([]wire.Message{message})[0]
	if got.From != id || got.Body != id {
		t.Fatalf("message bytes changed: %#v", got)
	}
	qinfo := wire.QueueInfo{OwnerID: []byte(id), Name: "team"}
	data, err = json.Marshal(qinfo)
	if err != nil {
		t.Fatal(err)
	}
	var queue wire.QueueInfo
	if err = json.Unmarshal(data, &queue); err != nil {
		t.Fatal(err)
	}
	if got := wire.Channels([]wire.QueueInfo{queue}); got[0].OwnerID != id || got[0].Name != "team" {
		t.Fatalf("owner bytes changed: %#v", got)
	}
}

func TestStandardErrorIdentity(t *testing.T) {
	for _, err := range []error{messaging.ErrUnsupported, messaging.ErrClosed, messaging.ErrFull, messaging.ErrDenied, messaging.ErrBusy, messaging.ErrUnregistered, messaging.ErrDuplicateAgent, messaging.ErrUnknownChannel, messaging.ErrTooLarge, messaging.ErrBatchTooSmall, messaging.ErrInvalidArgument, messaging.ErrConflict, messaging.ErrNoRecipients, messaging.ErrNotEmpty, messaging.ErrChannelClosing, context.Canceled, context.DeadlineExceeded} {
		if got := wire.Failure(err).Error(); !errors.Is(got, err) {
			t.Errorf("%v => %v", err, got)
		}
	}
	for _, test := range []struct {
		code string
		err  error
	}{
		{"unknown_queue", messaging.ErrUnknownChannel},
		{"queue_closing", messaging.ErrChannelClosing},
	} {
		if got := wire.Failure(test.err); got.Code != test.code {
			t.Errorf("%v encoded with code %q, want %q", test.err, got.Code, test.code)
		}
		if got := (wire.Response{Code: test.code}).Error(); !errors.Is(got, test.err) {
			t.Errorf("%q decoded as %v, want %v", test.code, got, test.err)
		}
	}
	custom := errors.New("application policy")
	got := wire.Failure(custom).Error()
	if got == nil || errors.Is(got, custom) {
		t.Fatalf("custom process-local identity crossed boundary: %v", got)
	}
}

func TestV1ChannelWireFormat(t *testing.T) {
	const deletion = `{"Protocol":1,"Namespace":"test","Sequence":2,"Kind":"begin_delete","AgentID":"b3duZXI=","Inbox":"inbox","Queue":"q","Outgoing":{"Body":null,"Urgency":0},"Read":{"MaxMessages":0,"MaxBytes":0,"Wait":false,"UrgentOnly":false},"Token":"delete","Delete":{"Discard":true}}`
	request, err := wire.DecodeRequest(strings.NewReader(deletion))
	if err != nil {
		t.Fatal(err)
	}
	if request.Protocol != wire.ProtocolVersion || request.Kind != "begin_delete" || request.Queue != "q" || request.Delete == nil || !request.Delete.Discard {
		t.Fatalf("decoded deletion: %+v", request)
	}
	encoded, err := json.Marshal(request)
	if err != nil || string(encoded) != deletion {
		t.Fatalf("serialized deletion: %s (%v)", encoded, err)
	}

	const listing = `{"Protocol":1,"Receipt":{"MessageID":"","Queue":"","Recipients":0},"Queues":[{"ID":"q","Name":"review","OwnerID":"b3duZXI=","Urgency":2,"Echo":true,"Subscribers":1,"Closing":true}]}`
	var response wire.Response
	if err := json.Unmarshal([]byte(listing), &response); err != nil {
		t.Fatal(err)
	}
	channels := wire.Channels(response.Queues)
	want := messaging.ChannelInfo{ID: "q", Name: "review", OwnerID: "owner", Urgency: messaging.Normal, Echo: true, Subscribers: 1, Closing: true}
	if len(channels) != 1 || channels[0] != want {
		t.Fatalf("decoded listing: %+v", channels)
	}
	encoded, err = json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var gotFields, wantFields map[string]any
	if err := json.Unmarshal(encoded, &gotFields); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(listing), &wantFields); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotFields, wantFields) {
		t.Fatalf("serialized listing: %s", encoded)
	}
}

func TestRequestDecodingRejectsUnknownFieldsAndInvalidValues(t *testing.T) {
	for name, body := range map[string]string{
		"unknown request field":     `{"Protocol":1,"UnexpectedPolicy":true}`,
		"unknown outgoing field":    `{"Outgoing":{"Body":"b2s=","UnexpectedPolicy":true}}`,
		"unknown read field":        `{"Read":{"MaxMessages":1,"UnexpectedPolicy":true}}`,
		"unknown options field":     `{"Options":{"UnexpectedPolicy":true}}`,
		"unknown delete field":      `{"Delete":{"UnexpectedPolicy":true}}`,
		"invalid protocol type":     `{"Protocol":"two"}`,
		"invalid identity type":     `{"AgentID":42}`,
		"invalid identity encoding": `{"AgentID":"!"}`,
		"trailing object":           `{"Protocol":1} {}`,
		"trailing invalid data":     `{"Protocol":1} invalid`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := wire.DecodeRequest(strings.NewReader(body)); err == nil {
				t.Fatalf("accepted invalid request: %s", body)
			}
		})
	}
}

func TestWireIdentityFieldsUseBase64Bytes(t *testing.T) {
	const identity = "/wDA"
	const body = "AP8="
	request, err := wire.DecodeRequest(strings.NewReader(`{"Kind":"publish","AgentID":"` + identity + `","Outgoing":{"Body":"` + body + `"}} ` + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if string(request.AgentID) != string([]byte{255, 0, 192}) || string(request.Outgoing.Body) != string([]byte{0, 255}) {
		t.Fatalf("decoded bytes: %#v", request)
	}
	for _, test := range []struct {
		name  string
		value any
		field string
	}{
		{"request", request, "AgentID"},
		{"message", wire.Message{From: []byte{255, 0, 192}, Body: []byte{0, 255}}, "From"},
		{"queue", wire.QueueInfo{OwnerID: []byte{255, 0, 192}}, "OwnerID"},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw, err := json.Marshal(test.value)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err = json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if string(fields[test.field]) != `"/wDA"` {
				t.Fatalf("identity field = %s", fields[test.field])
			}
		})
	}
	var response wire.Response
	if err = json.Unmarshal([]byte(`{"Messages":[{"From":"/wDA","Body":"AP8="}],"Queues":[{"OwnerID":"/wDA","Name":"team"}]}`), &response); err != nil {
		t.Fatal(err)
	}
	messages := wire.Messages(response.Messages)
	queues := wire.Channels(response.Queues)
	response.Messages[0].From[0] = 0
	response.Messages[0].Body[0] = 1
	response.Queues[0].OwnerID[0] = 0
	if messages[0].From != string([]byte{255, 0, 192}) || messages[0].Body != string([]byte{0, 255}) || queues[0].OwnerID != string([]byte{255, 0, 192}) {
		t.Fatal("SDK projections lost bytes or share mutable wire storage")
	}
}
