package credential

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"
)

func TestNativeKeychainSmoke(t *testing.T) {
	if os.Getenv("ZENLOOP_KEYCHAIN_TESTS") != "1" {
		t.Skip("set ZENLOOP_KEYCHAIN_TESTS=1 to test an isolated entry in your unlocked OS store")
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	provider := "test-" + hex.EncodeToString(random)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := DeleteKeychain(ctx, provider); err != nil {
			t.Errorf("remove isolated keychain entry %s: %v", provider, err)
		}
	})
	for _, key := range []string{"test-value-A", "test-value-B"} {
		if err := StoreKeychain(t.Context(), provider, key); err != nil {
			t.Fatal(err)
		}
		if state, err := InspectKeychain(t.Context(), provider); state != KeychainPresent || err != nil {
			t.Fatalf("state=%s error=%v", state, err)
		}
		if value, err := (Config{Source: Keychain}).Resolve(t.Context(), provider); value != key || err != nil {
			t.Fatalf("read: %v", err)
		}
		if err := AuthorizeKeychain(t.Context(), provider); err != nil {
			t.Fatalf("authorize existing entry: %v", err)
		}
		if value, err := (Config{Source: Keychain}).Resolve(t.Context(), provider); value != key || err != nil {
			t.Fatalf("authorization changed the stored value: %v", err)
		}
	}
	if err := DeleteKeychain(t.Context(), provider); err != nil {
		t.Fatal(err)
	}
	if state, err := InspectKeychain(t.Context(), provider); state != KeychainMissing || err != nil {
		t.Fatalf("state=%s error=%v", state, err)
	}
}
