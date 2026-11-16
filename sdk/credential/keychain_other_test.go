//go:build (!darwin && !linux) || (darwin && !cgo)

package credential

import "testing"

func TestUnavailableNativeKeychain(t *testing.T) {
	if state, err := InspectKeychain(t.Context(), "openai"); state != KeychainUnavailable || err != nil {
		t.Fatalf("state=%s error=%v", state, err)
	}
	if key, err := (Config{Source: Keychain}).Resolve(t.Context(), "openai"); key != "" || err == nil {
		t.Fatal("unsupported native keychain succeeded")
	}
}
