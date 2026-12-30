package sdk

import (
	"github.com/tfukaza/zenloop/sdk/internal/identity"
	"github.com/tfukaza/zenloop/sdk/model"
)

const (
	// RuntimeContextKind stores a catalog revision in conversation order.
	RuntimeContextKind = "zenloop.runtime"
	// RuntimeBaselineKind stores a catalog revision selected for the next context epoch.
	RuntimeBaselineKind = "zenloop.runtime-baseline"
	// RuntimeEventKind stores a configuration outcome or task lifecycle event.
	RuntimeEventKind = "zenloop.runtime-event"
	// RuntimeContinuationKind stores an instruction scoped to one task response.
	RuntimeContinuationKind = "zenloop.runtime-continuation"
)

// RuntimeContextRecord describes a retained catalog revision or task continuation.
type RuntimeContextRecord struct {
	Key       string `json:"key,omitempty"`
	Revision  uint64 `json:"revision,omitempty"`
	Removed   bool   `json:"removed,omitempty"`
	TaskID    string `json:"task_id,omitempty"`
	ModelCall int    `json:"model_call,omitempty"`
}

func runtimeEntry(kind, text string, record RuntimeContextRecord) ContextMessage {
	return ContextMessage{ID: MessageID(identity.Opaque()), Kind: kind, Runtime: record,
		Message: model.NewMessage(model.MessageInput{Role: model.Developer, Text: text})}
}

func hasRuntimeEntry(entry ContextMessage) bool {
	switch entry.Kind {
	case RuntimeContextKind, RuntimeBaselineKind, RuntimeEventKind, RuntimeContinuationKind:
		return true
	default:
		return false
	}
}
