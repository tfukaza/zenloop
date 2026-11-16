package garden

import (
	"testing"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
)

func TestSequencePrecisionBoundary(t *testing.T) {
	current := &clientState{Sequence: wire.MaxSequence - 1}
	request := wire.Request{Sequence: wire.MaxSequence}
	if result, cached := sequenceResult(current, request, "last"); cached {
		t.Fatalf("last precise sequence rejected: %+v", result)
	}
	current.Sequence = wire.MaxSequence
	current.Fingerprint = "last"
	current.Result = wire.Response{Count: 7}
	if result, cached := sequenceResult(current, request, "last"); !cached || result.Count != 7 {
		t.Fatalf("last precise result not replayed: %+v %v", result, cached)
	}
	for _, sequence := range []uint64{wire.MaxSequence + 1, 0, wire.MaxSequence - 1} {
		request.Sequence = sequence
		if result, cached := sequenceResult(current, request, "last"); !cached || result.Code != wire.Stale {
			t.Fatalf("exhausted sequence %d accepted: %+v %v", sequence, result, cached)
		}
	}
}
