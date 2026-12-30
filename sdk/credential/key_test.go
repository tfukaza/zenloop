package credential

import (
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{"key\n", true}, {" \tkey\r\n", true}, {strings.Repeat("k", MaxBytes), true},
		{"", false}, {" \n", false}, {"key\nother", false}, {"key\rother", false},
		{"key\x00", false}, {strings.Repeat("k", MaxBytes+1), false},
	} {
		key, err := Validate(tc.value)
		if (err == nil) != tc.ok || (!tc.ok && key != "") {
			t.Fatalf("validation success=%t, want %t", err == nil, tc.ok)
		}
	}
}
