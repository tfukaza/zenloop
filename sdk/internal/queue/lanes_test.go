package queue

import (
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

type entry struct {
	id     int
	lane   messaging.Urgency
	update bool
}

func (e entry) Urgency() messaging.Urgency { return e.lane }
func (e entry) Configuration() bool        { return e.update }

func TestTakeConfigurationPreservesBothLanes(t *testing.T) {
	normalUpdate := entry{1, messaging.Normal, true}
	urgentUpdate := entry{2, messaging.Urgent, true}
	normalInput := entry{3, messaging.Normal, false}
	laterUpdate := entry{4, messaging.Normal, true}
	pending := []entry{normalUpdate, urgentUpdate, normalInput, laterUpdate}
	remaining, picked := TakeConfiguration(pending, 4)
	if want := []entry{urgentUpdate, normalUpdate}; !slices.Equal(picked, want) {
		t.Fatalf("picked %v, want %v", picked, want)
	}
	if want := []entry{normalInput, laterUpdate}; !slices.Equal(remaining, want) {
		t.Fatalf("remaining %v, want %v", remaining, want)
	}
	if ConfigurationFirst(remaining) {
		t.Fatal("input at the head allowed a later update through")
	}
}
