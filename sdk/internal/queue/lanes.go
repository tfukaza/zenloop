// Package queue selects operation batches by urgency and preserves lane order.
package queue

import (
	"slices"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

// Entry is a queued operation with a known urgency and configuration behavior.
type Entry interface {
	Urgency() messaging.Urgency
	Configuration() bool
}

// Take claims a bounded batch. An urgent boundary leaves the normal lane
// untouched. Remaining entries stay in their original submission order.
func Take[T Entry](pending []T, limit int, includeNormal bool) (remaining, picked []T) {
	for _, urgency := range []messaging.Urgency{messaging.Urgent, messaging.Normal} {
		if urgency == messaging.Normal && !includeNormal {
			break
		}
		for _, entry := range pending {
			if entry.Urgency() == urgency && len(picked) < limit {
				picked = append(picked, entry)
			}
		}
	}
	return remove(pending, picked), picked
}

// TakeConfiguration claims a bounded prefix of updates in delivery order. An
// input at the head stops configuration delivery, even if more updates follow.
func TakeConfiguration[T Entry](pending []T, limit int) (remaining, picked []T) {
scan:
	for _, urgency := range []messaging.Urgency{messaging.Urgent, messaging.Normal} {
		for _, entry := range pending {
			if entry.Urgency() != urgency {
				continue
			}
			if !entry.Configuration() || len(picked) == limit {
				break scan
			}
			picked = append(picked, entry)
		}
	}
	return remove(pending, picked), picked
}

// ConfigurationFirst reports whether the highest-priority entry is an update.
func ConfigurationFirst[T Entry](pending []T) bool {
	for _, urgency := range []messaging.Urgency{messaging.Urgent, messaging.Normal} {
		for _, entry := range pending {
			if entry.Urgency() == urgency {
				return entry.Configuration()
			}
		}
	}
	return false
}

func remove[T Entry](pending, picked []T) []T {
	urgent, normal := 0, 0
	for _, entry := range picked {
		if entry.Urgency() == messaging.Urgent {
			urgent++
		} else {
			normal++
		}
	}
	if urgent == 0 && normal == 0 {
		return pending
	}
	return slices.DeleteFunc(pending, func(entry T) bool {
		switch entry.Urgency() {
		case messaging.Urgent:
			if urgent > 0 {
				urgent--
				return true
			}
		case messaging.Normal:
			if normal > 0 {
				normal--
				return true
			}
		}
		return false
	})
}
