package sdk

import (
	"github.com/tfukaza/zenloop/sdk/model"
)

func (a *Session) appendRuntimeEvent(text string, scope RuntimeContextRecord) error {
	return a.commitTransition(runtimeEntry(RuntimeEventKind, "[Runtime event]\n"+text, scope), nil)
}

func (a *Session) closeInterruptedContinuations(taskID string) error {
	a.mu.Lock()
	var interrupted []MessageID
	closed := make(map[string]bool)
	for n := a.history.tail; n != nil && n.value.Message.Role() != model.Assistant; n = n.prev {
		entry := n.value
		if entry.Kind == RuntimeEventKind && entry.Runtime.Key != "" {
			closed[entry.Runtime.Key] = true
		}
		if entry.Kind == RuntimeContinuationKind && entry.Runtime.TaskID != taskID && !closed[string(entry.ID)] {
			interrupted = append(interrupted, entry.ID)
		}
	}
	a.mu.Unlock()
	for _, id := range interrupted {
		if err := a.appendRuntimeEvent("The preceding task was interrupted. Its continuation instruction has expired. Continue the current assignment.", RuntimeContextRecord{Key: string(id)}); err != nil {
			return err
		}
	}
	return nil
}

func (a *Session) appendRuntimeContinuation(taskID string, call int, text string) error {
	if text == "" {
		text = "Continue the current task."
	}
	text = "[Runtime event]\nFor the next response of the task immediately preceding this record only: " + text
	return a.commitTransition(runtimeEntry(RuntimeContinuationKind, text, RuntimeContextRecord{TaskID: taskID, ModelCall: call}), nil)
}
