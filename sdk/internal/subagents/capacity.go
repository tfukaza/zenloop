// Package subagents owns admission limits and tool contracts for child agents.
package subagents

// Reservations counts children being initialized. The runtime serializes each
// reservation with publication and removal from the live agent tree.
type Reservations struct{ pending int }

func (r *Reservations) Pending() int { return r.pending }

// CanReserve checks a batch against retained children and other preparations.
func (r *Reservations) CanReserve(retained, requested, limit int) bool {
	return retained+r.pending+requested <= limit
}

// Add records a reservation that the caller checked under the same lock.
func (r *Reservations) Add(count int) { r.pending += count }

// Reserve admits a batch against retained children and concurrent preparations.
func (r *Reservations) Reserve(retained, requested, limit int) bool {
	if !r.CanReserve(retained, requested, limit) {
		return false
	}
	r.Add(requested)
	return true
}

// CanPublish checks the current limit again after initialization. Other pending
// batches will check the limit independently when they try to publish.
func CanPublish(retained, requested, limit int) bool {
	return retained+requested <= limit
}

// Release returns a batch's reservations after publication or teardown.
func (r *Reservations) Release(count int) { r.pending -= count }
