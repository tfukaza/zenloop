package messagingwire_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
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
	if got := wire.Queues([]wire.QueueInfo{queue}); got[0].OwnerID != id || got[0].Name != "team" {
		t.Fatalf("owner bytes changed: %#v", got)
	}
}

func TestStandardErrorIdentity(t *testing.T) {
	for _, err := range []error{messaging.ErrUnsupported, messaging.ErrClosed, messaging.ErrFull, messaging.ErrDenied, messaging.ErrBusy, messaging.ErrUnregistered, messaging.ErrDuplicateAgent, messaging.ErrUnknownQueue, messaging.ErrTooLarge, messaging.ErrBatchTooSmall, messaging.ErrInvalidArgument, messaging.ErrConflict, messaging.ErrNoRecipients, messaging.ErrNotEmpty, messaging.ErrQueueClosing, context.Canceled, context.DeadlineExceeded} {
		if got := wire.Failure(err).Error(); !errors.Is(got, err) {
			t.Errorf("%v => %v", err, got)
		}
	}
	custom := errors.New("application policy")
	got := wire.Failure(custom).Error()
	if got == nil || errors.Is(got, custom) {
		t.Fatalf("custom process-local identity crossed boundary: %v", got)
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
	queues := wire.Queues(response.Queues)
	response.Messages[0].From[0] = 0
	response.Messages[0].Body[0] = 1
	response.Queues[0].OwnerID[0] = 0
	if messages[0].From != string([]byte{255, 0, 192}) || messages[0].Body != string([]byte{0, 255}) || queues[0].OwnerID != string([]byte{255, 0, 192}) {
		t.Fatal("SDK projections lost bytes or share mutable wire storage")
	}
}
