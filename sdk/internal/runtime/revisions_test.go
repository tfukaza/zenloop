package runtime

import (
	"slices"
	"testing"
)

func TestDiffSeedsSelectedFactsAndRecordsRemovals(t *testing.T) {
	before := map[string]string{ChannelKey("old"): "old"}
	after := map[string]string{
		IdentityKey:               "self",
		DeferredToolKey("search"): "suggested",
		AgentInstanceKey("child"): "child",
	}
	changes, revision := Diff(before, after, CatalogDiff{Revision: 6, Initial: true, Sections: []string{IdentitySection}})
	want := []Change[string]{
		{Fact: "suggested", Revision: 7, Baseline: true},
		{Fact: "self", Revision: 8, Baseline: true},
		{Fact: "old", Revision: 9, Removed: true},
	}
	if revision != 9 || !slices.Equal(changes, want) {
		t.Fatalf("changes at revision %d = %+v, want %+v", revision, changes, want)
	}
}
