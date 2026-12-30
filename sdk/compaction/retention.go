package compaction

import (
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func retention(window sdk.ContextWindow, n int, taskID string, modelCall int) ([]sdk.ContextMessage, map[sdk.MessageID]bool, error) {
	cursor, err := window.UnitCursor()
	if err != nil {
		return nil, nil, err
	}
	protected := make(map[sdk.MessageID]bool)
	var selected []sdk.ContextUnit
	latest, latestUser, awaitingResponse := true, true, true
	for unit, ok := cursor.Prev(); ok; unit, ok = cursor.Prev() {
		messages := unit.Messages()
		entry := messages.At(0)
		active := taskID != "" && entry.Runtime.TaskID == taskID && entry.Runtime.ModelCall == modelCall
		var fixed bool
		switch entry.Kind {
		case checkpointKind, sdk.RuntimeContextKind, sdk.RuntimeBaselineKind:
			continue
		case sdk.RuntimeContinuationKind:
			if !active {
				continue
			}
			fixed = true
		case sdk.RuntimeEventKind:
			fixed = active || (awaitingResponse && entry.Runtime.ModelCall == 0 && (entry.Runtime.TaskID == "" || entry.Runtime.TaskID == taskID))
		default:
			if entry.Message.Role() == model.Assistant {
				awaitingResponse = false
			}
			fixed = latest || (latestUser && entry.Message.Role() == model.User)
			latest = false
			if entry.Message.Role() == model.User {
				latestUser = false
			}
		}
		if fixed {
			for _, message := range messages.All() {
				protected[message.ID] = true
			}
		}
		if fixed || n > 0 {
			selected = append(selected, unit)
		}
		if entry.Kind != sdk.RuntimeContinuationKind {
			n -= messages.Len()
		}
	}
	var out []sdk.ContextMessage
	for i := len(selected) - 1; i >= 0; i-- {
		for _, entry := range selected[i].Messages().All() {
			out = append(out, entry)
		}
	}
	return out, protected, nil
}

func reduceRetention(entries []sdk.ContextMessage, protected map[sdk.MessageID]bool) []sdk.ContextMessage {
	window := sdk.NewContextWindow(sdk.ContextWindowInput{Messages: entries})
	cursor, err := window.UnitCursor()
	if err != nil {
		return entries
	}
	var units []sdk.ContextUnit
	for u, ok := cursor.Prev(); ok; u, ok = cursor.Prev() {
		units = append(units, u)
	}
	remove := make(map[sdk.MessageID]bool)
	optional := 0
	for _, u := range units {
		fixed := false
		for _, m := range u.Messages().All() {
			fixed = fixed || protected[m.ID]
		}
		if !fixed {
			optional++
		}
	}
	remaining := (optional + 1) / 2
	for i := len(units) - 1; i >= 0 && remaining > 0; i-- {
		fixed := false
		for _, m := range units[i].Messages().All() {
			fixed = fixed || protected[m.ID]
		}
		if fixed {
			continue
		}
		for _, m := range units[i].Messages().All() {
			remove[m.ID] = true
		}
		remaining--
	}
	out := make([]sdk.ContextMessage, 0, len(entries))
	for _, m := range entries {
		if !remove[m.ID] {
			out = append(out, m)
		}
	}
	return out
}
