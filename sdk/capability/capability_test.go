package capability_test

import (
	"maps"
	"testing"

	"github.com/tfukaza/zenloop/sdk/capability"
)

func TestMergePreservesConfigurationAndOwnership(t *testing.T) {
	base := capability.Update{Tools: map[string]bool{"read": true, "edit": true}}
	patch := capability.Update{Tools: map[string]bool{"edit": false, "write": true}, Skills: map[string]bool{}}
	got := base.Clone()
	got.Merge(patch)
	want := map[string]bool{"read": true, "edit": false, "write": true}
	if !maps.Equal(got.Tools, want) || got.Skills == nil || len(got.Skills) != 0 || got.Subagents != nil {
		t.Fatalf("merged update = %#v", got)
	}
	got.Tools["read"] = false
	got.Tools["write"] = false
	got.Skills["review"] = true
	if !base.Tools["read"] || !base.Tools["edit"] || !patch.Tools["write"] || len(patch.Skills) != 0 {
		t.Fatalf("merged update aliased an input: base=%#v patch=%#v", base, patch)
	}
}
