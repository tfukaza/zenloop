package embedded

import "github.com/tfukaza/zenloop/sdk/messaging"

type fifo struct {
	items []messaging.Message
	head  int
}

func (q *fifo) pending() []messaging.Message { return q.items[q.head:] }

func (q *fifo) remove(n int) {
	clear(q.items[q.head : q.head+n])
	q.head += n
	if q.head == len(q.items) {
		q.items = nil
		q.head = 0
		return
	}
	if q.head >= 64 && q.head >= len(q.items)-q.head {
		remaining := copy(q.items, q.items[q.head:])
		clear(q.items[remaining:])
		q.items = q.items[:remaining]
		q.head = 0
	}
}

type selection struct {
	messages []messaging.Message
	counts   [2]int
	bytes    int
}

// selectBatch counts first, allocating only the selected headers. It stops at
// the first byte-budget boundary rather than skipping to a lower-priority lane.
func (a *agent) selectBatch(opts messaging.ReadOptions, consuming bool) (selection, error) {
	var s selection
	n := 0
	for lane := range a.lanes {
		if lane == 1 && opts.UrgentOnly {
			break
		}
		for _, m := range a.lanes[lane].pending() {
			if consuming {
				if c := a.broker.channels[m.Queue]; c != nil && c.closing {
					return a.snapshot(s), nil
				}
			}
			if n == opts.MaxMessages {
				break
			}
			if len(m.Body) > opts.MaxBytes-s.bytes {
				if n == 0 {
					return s, messaging.ErrBatchTooSmall
				}
				return a.snapshot(s), nil
			}
			s.counts[lane]++
			n++
			s.bytes += len(m.Body)
		}
		if n == opts.MaxMessages {
			break
		}
	}
	return a.snapshot(s), nil
}

func (a *agent) snapshot(s selection) selection {
	n := s.counts[0] + s.counts[1]
	if n == 0 {
		return s
	}
	s.messages = make([]messaging.Message, 0, n)
	for lane, n := range s.counts {
		s.messages = append(s.messages, a.lanes[lane].pending()[:n]...)
	}
	return s
}

func (a *agent) clear() {
	close(a.notifications)
	a.lanes = [2]fifo{}
	a.members = nil
	a.count = 0
	a.bytes = 0
}

// reserves inspects broker-owned prefixes, never the handler's mutable snapshot.
func (a *agent) reserves(id messaging.QueueID) bool {
	for lane, n := range a.reserved {
		for _, m := range a.lanes[lane].pending()[:n] {
			if m.Queue == id {
				return true
			}
		}
	}
	return false
}

// dropQueue preserves reserved prefixes and FIFO order. Its caller waits for any
// reservation that includes id before removing that channel's unread deliveries.
func (a *agent) dropQueue(id messaging.QueueID) (count, bytes int) {
	for lane := range a.lanes {
		q := &a.lanes[lane]
		pending := q.pending()
		kept := a.reserved[lane]
		for _, m := range pending[kept:] {
			if m.Queue == id {
				count++
				bytes += len(m.Body)
			} else {
				pending[kept] = m
				kept++
			}
		}
		clear(pending[kept:])
		q.items = q.items[:q.head+kept]
		if kept == 0 {
			q.items = nil
			q.head = 0
		}
	}
	a.count -= count
	a.bytes -= bytes
	a.broker.count -= count
	a.broker.bytes -= bytes
	return count, bytes
}
