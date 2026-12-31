package subagents

import "testing"

func TestReservationsCountConcurrentBatches(t *testing.T) {
	var pending Reservations
	if !pending.Reserve(1, 2, 3) {
		t.Fatal("batch that fits was rejected")
	}
	if pending.Reserve(1, 1, 3) || pending.Pending() != 2 {
		t.Fatal("concurrent initialization did not count toward the limit")
	}
	if CanPublish(1, 2, 2) {
		t.Fatal("pending batch exceeded the lowered limit")
	}
	pending.Release(2)
	if !pending.Reserve(1, 1, 2) {
		t.Fatal("failed batch did not release its reservation")
	}
}
