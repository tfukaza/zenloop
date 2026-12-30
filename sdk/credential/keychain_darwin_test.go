//go:build darwin && cgo

package credential

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMacInteractionPolicyRestored(t *testing.T) {
	get, set, native := macInteractionAllowed, macSetInteractionAllowed, macKeychainOperation
	t.Cleanup(func() { macInteractionAllowed, macSetInteractionAllowed, macKeychainOperation = get, set, native })
	for _, allowed := range []bool{true, false} {
		for _, op := range []keychainOperation{keychainRead, keychainStore, keychainDelete, keychainInspect, keychainAuthorize} {
			var changes []bool
			macInteractionAllowed = func() (bool, error) { return allowed, nil }
			macSetInteractionAllowed = func(value bool) error { changes = append(changes, value); return nil }
			macKeychainOperation = func(context.Context, keychainOperation, string, string, string) (string, KeychainState, error) {
				if !reflect.DeepEqual(changes, []bool{op == keychainAuthorize}) {
					t.Errorf("operation %d has incorrect UI policy: %v", op, changes)
				}
				return "", KeychainDenied, nil
			}
			if _, state, err := platformKeychain(t.Context(), op, "com.zenloop.api-keys", "test", ""); state != KeychainDenied || err != nil {
				t.Fatalf("native result %s %v", state, err)
			}
			if !reflect.DeepEqual(changes, []bool{op == keychainAuthorize, allowed}) {
				t.Errorf("policy not restored: %v", changes)
			}
		}
	}
	macInteractionAllowed = func() (bool, error) { return true, nil }
	sets := 0
	macSetInteractionAllowed = func(bool) error {
		sets++
		if sets == 2 {
			return errors.New("restore failed")
		}
		return nil
	}
	macKeychainOperation = func(context.Context, keychainOperation, string, string, string) (string, KeychainState, error) {
		return "private", KeychainPresent, nil
	}
	if value, state, err := platformKeychain(t.Context(), keychainRead, "com.zenloop.api-keys", "test", ""); value != "" || state != KeychainUnavailable || err == nil {
		t.Fatalf("restore failure not surfaced: %s %v", state, err)
	}
}

func TestMacCanceledGateNeverCallsNative(t *testing.T) {
	get, set, native := macInteractionAllowed, macSetInteractionAllowed, macKeychainOperation
	t.Cleanup(func() { macInteractionAllowed, macSetInteractionAllowed, macKeychainOperation = get, set, native })
	macInteractionAllowed = func() (bool, error) { t.Error("canceled call inspected UI policy"); return true, nil }
	macSetInteractionAllowed = func(bool) error { t.Error("canceled call changed UI policy"); return nil }
	macKeychainOperation = func(context.Context, keychainOperation, string, string, string) (string, KeychainState, error) {
		t.Error("canceled call entered native")
		return "", KeychainPresent, nil
	}
	macKeychainGate <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := platformKeychain(ctx, keychainRead, "com.zenloop.api-keys", "test", "")
	<-macKeychainGate
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel identity: %v", err)
	}
}

func TestMacConcurrentWaiterCannotChangeInteractionPolicy(t *testing.T) {
	get, set, native := macInteractionAllowed, macSetInteractionAllowed, macKeychainOperation
	t.Cleanup(func() { macInteractionAllowed, macSetInteractionAllowed, macKeychainOperation = get, set, native })
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	var reads, writes, nativeCalls atomic.Int32
	macInteractionAllowed = func() (bool, error) { reads.Add(1); return true, nil }
	macSetInteractionAllowed = func(bool) error { writes.Add(1); return nil }
	macKeychainOperation = func(context.Context, keychainOperation, string, string, string) (string, KeychainState, error) {
		if nativeCalls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return "", KeychainPresent, nil
	}
	owner := make(chan error, 1)
	ownerDone := make(chan struct{})
	go func() {
		defer close(ownerDone)
		_, _, err := platformKeychain(t.Context(), keychainInspect, "com.zenloop.api-keys", "test", "")
		owner <- err
	}()
	t.Cleanup(func() { once.Do(func() { close(release) }); <-ownerDone })
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("native call did not start")
	}
	base, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	waiterCtx := &observedContext{Context: base, waiting: make(chan struct{})}
	waiter := make(chan error, 1)
	waiterDone := make(chan struct{})
	go func() {
		defer close(waiterDone)
		_, _, err := platformKeychain(waiterCtx, keychainInspect, "com.zenloop.api-keys", "test", "")
		waiter <- err
	}()
	t.Cleanup(func() { cancel(); once.Do(func() { close(release) }); <-waiterDone })
	select {
	case <-waiterCtx.waiting:
	case <-time.After(3 * time.Second):
		t.Fatal("second caller never waited for native gate")
	}
	cancel()
	select {
	case err := <-waiter:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter cancellation: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("gate waiter ignored cancellation")
	}
	if reads.Load() != 1 || writes.Load() != 1 || nativeCalls.Load() != 1 {
		t.Fatalf("waiter touched native state: reads=%d writes=%d native=%d", reads.Load(), writes.Load(), nativeCalls.Load())
	}
	once.Do(func() { close(release) })
	select {
	case err := <-owner:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("owner did not finish")
	}
	if writes.Load() != 2 {
		t.Fatal("owner did not restore interaction policy")
	}
}

type observedContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *observedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}
