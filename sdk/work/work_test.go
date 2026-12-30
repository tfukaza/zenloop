package work_test

import (
	"testing"

	"github.com/tfukaza/zenloop/sdk/work"
)

func TestLifetimeValidAcceptsOnlyDeclaredLifetimes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		lifetime work.Lifetime
		want     bool
	}{
		{"session", work.SessionLifetime, true},
		{"task", work.TaskLifetime, true},
		{"below session", work.SessionLifetime - 1, false},
		{"above task", work.TaskLifetime + 1, false},
	} {
		if got := tc.lifetime.Valid(); got != tc.want {
			t.Errorf("%s: Lifetime(%d).Valid()=%v want %v", tc.name, tc.lifetime, got, tc.want)
		}
	}
	var zero work.Lifetime
	if zero != work.SessionLifetime || !zero.Valid() {
		t.Errorf("zero Lifetime=%d valid=%v, want valid SessionLifetime", zero, zero.Valid())
	}
}
