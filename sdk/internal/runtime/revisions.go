package runtime

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/internal/prompt"
)

// CatalogDiff selects records for either a model request or a configuration
// update. Before the first request, updates leave deferred-tool baselines to
// that request.
type CatalogDiff struct {
	Revision         uint64
	Initial          bool
	Update           bool
	PreviousSections []string
	Sections         []string
}

// Change describes one new, updated, or removed catalog fact.
type Change[Fact any] struct {
	Fact     Fact
	Revision uint64
	Removed  bool
	Baseline bool
}

// Diff emits changed facts in key order, followed by removals in key order.
func Diff[Fact comparable](before, after map[string]Fact, d CatalogDiff) ([]Change[Fact], uint64) {
	revision := d.Revision
	seeding := d.Initial && !d.Update
	var changes []Change[Fact]
	for _, key := range slices.Sorted(maps.Keys(after)) {
		fact := after[key]
		previous, found := before[key]
		section := Section(key)
		if d.Initial && d.Update && section == DeferredToolsSection {
			continue
		}
		selected := slices.Contains(d.Sections, section)
		baseline := seeding && (selected || section == DeferredToolsSection)
		addedSection := d.Update && !d.Initial && selected && !slices.Contains(d.PreviousSections, section)
		if baseline || addedSection || previous != fact || seeding && key == ResultSubmissionKey {
			if seeding && !baseline && !found && strings.HasPrefix(key, agentInstancePrefix) {
				continue
			}
			revision++
			changes = append(changes, Change[Fact]{Fact: fact, Revision: revision, Baseline: baseline})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(before)) {
		if d.Initial && d.Update && InSection(key, DeferredToolsSection) {
			continue
		}
		if _, ok := after[key]; !ok {
			revision++
			changes = append(changes, Change[Fact]{Fact: before[key], Revision: revision, Removed: true})
		}
	}
	return changes, revision
}

// RenderFact formats a catalog record for the agent's conversation.
func RenderFact(key, text string, revision uint64, removed bool) string {
	disposition := "available"
	if removed {
		disposition, text = "removed", ""
	}
	return fmt.Sprintf("[Runtime context]\n<resource key=\"%s\" revision=\"%d\" state=\"%s\">%s</resource>", prompt.Text(key), revision, disposition, text)
}
