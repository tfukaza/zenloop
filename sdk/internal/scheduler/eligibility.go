package scheduler

// Work describes the deliverable queues for an agent whose lifetime permits
// scheduling. The runtime samples it under the agent lock.
type Work struct {
	AssignedOrRoot     bool
	Resumable          bool
	Failed             bool
	ConfigurationFirst bool
	Pending            bool
	Completion         bool
	Inbox              bool
}

// Ready reports whether a boundary can apply pending work. The history check
// is deferred until the only available work would append to it.
func (w Work) Ready(validHistory func() bool) bool {
	if !w.AssignedOrRoot && !w.ConfigurationFirst && !w.Completion {
		return false
	}
	if w.ConfigurationFirst && !w.Failed {
		return true
	}
	if w.Resumable && w.Pending {
		return true
	}
	return (w.Completion || w.Resumable && w.Inbox) && validHistory()
}
