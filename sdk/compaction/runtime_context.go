package compaction

import (
	"encoding/json"
	"hash/crc32"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk"
)

func runtimeBaseline(window sdk.ContextWindow) []sdk.ContextMessage {
	var latest map[string]sdk.ContextMessage
	for _, entry := range window.All() {
		if entry.Kind != sdk.RuntimeContextKind && entry.Kind != sdk.RuntimeBaselineKind {
			continue
		}
		key := entry.Runtime.Key
		if latest == nil {
			latest = make(map[string]sdk.ContextMessage)
		}
		if previous, found := latest[key]; !found || previous.Runtime.Revision <= entry.Runtime.Revision {
			latest[key] = entry
		}
	}
	if len(latest) == 0 {
		return nil
	}
	entries := make([]sdk.ContextMessage, 0, len(latest))
	for _, entry := range latest {
		if entry.Runtime.Removed {
			continue
		}
		entry.Kind = sdk.RuntimeBaselineKind
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b sdk.ContextMessage) int { return strings.Compare(a.Runtime.Key, b.Runtime.Key) })
	return entries
}

func isRuntimeControl(entry sdk.ContextMessage) bool {
	return entry.Kind == sdk.RuntimeContinuationKind || entry.Kind == sdk.RuntimeEventKind
}

type runtimeCandidate struct {
	ID      sdk.MessageID `json:"id"`
	Context string        `json:"context"`
}

const maxRuntimeCandidates = 32

// Starting after a different key each epoch avoids repeatedly offering the
// same retained prefix when the model keeps all previous candidates.
func runtimeCandidateStart(window sdk.ContextWindow, entries int) int {
	if entries <= maxRuntimeCandidates {
		return 0
	}
	for _, message := range window.All() {
		if message.Kind == checkpointKind {
			return int(uint64(crc32.ChecksumIEEE([]byte(message.ID))) % uint64(entries))
		}
	}
	return 0
}

func runtimeCandidates(entries []sdk.ContextMessage, start int, taskID string, protected map[string]bool, exposures toolExposures) []runtimeCandidate {
	const maxTextBytes = 240
	var candidates []runtimeCandidate
	total := len(entries) + exposures.candidateCount()
	for offset := 0; offset < total && len(candidates) < maxRuntimeCandidates; offset++ {
		idx := (start + offset) % total
		var id sdk.MessageID
		var text string
		if idx < len(entries) {
			entry := entries[idx]
			if protected[entry.Runtime.Key] || (entry.Runtime.TaskID != "" && entry.Runtime.TaskID == taskID) {
				continue
			}
			id, text = entry.ID, entry.Message.Text()
		} else {
			entry := exposures.entries[idx-len(entries)]
			definition := entry.Definition
			if exposures.protected[definition.Name()] {
				continue
			}
			id, text = entry.ID, "Loaded tool "+definition.Name()+": "+definition.Description()
		}
		if len(text) > maxTextBytes {
			end := maxTextBytes
			for !utf8.RuneStart(text[end]) {
				end--
			}
			text = text[:end] + "…"
		}
		candidates = append(candidates, runtimeCandidate{ID: id, Context: text})
	}
	return candidates
}

func runtimeManifest(offered []runtimeCandidate) string {
	encoded, _ := json.Marshal(offered)
	return string(encoded)
}

func keepRuntimeBaseline(entries []sdk.ContextMessage, discard map[sdk.MessageID]struct{}) []sdk.ContextMessage {
	return slices.DeleteFunc(entries, func(entry sdk.ContextMessage) bool {
		_, remove := discard[entry.ID]
		return remove
	})
}
