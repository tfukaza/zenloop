package credential

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type secretStep struct {
	path   dbus.ObjectPath
	method string
	body   []any
	err    error
	check  func([]any)
}
type scriptedSecretBus struct {
	t     *testing.T
	steps []secretStep
}

func (b *scriptedSecretBus) call(ctx context.Context, path dbus.ObjectPath, method string, args ...any) ([]any, error) {
	b.t.Helper()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(b.steps) == 0 {
		b.t.Errorf("unexpected secret service call: %s %s", path, method)
		return nil, errors.New("unexpected call")
	}
	step := b.steps[0]
	b.steps = b.steps[1:]
	if path != step.path || method != step.method {
		b.t.Errorf("call %s %s want %s %s", path, method, step.path, step.method)
		return nil, errors.New("unexpected call")
	}
	if step.check != nil {
		step.check(args)
	}
	return step.body, step.err
}
func (b *scriptedSecretBus) close() {}
func newScriptBus(t *testing.T, steps ...secretStep) *scriptedSecretBus {
	t.Helper()
	b := &scriptedSecretBus{t: t, steps: steps}
	t.Cleanup(func() {
		if len(b.steps) != 0 {
			t.Errorf("%d expected secret service calls missing", len(b.steps))
		}
	})
	return b
}

const testCollection dbus.ObjectPath = "/collection/default"
const testItem dbus.ObjectPath = "/collection/default/item"
const testSession dbus.ObjectPath = "/session/test"

func secretPrefix(t *testing.T, locked bool) []secretStep {
	return []secretStep{
		{path: secretRoot, method: "org.freedesktop.Secret.Service.ReadAlias", body: []any{testCollection}, check: func(args []any) {
			if !reflect.DeepEqual(args, []any{"default"}) {
				t.Error("wrong default alias argument")
			}
		}},
		{path: testCollection, method: "org.freedesktop.DBus.Properties.Get", body: []any{dbus.MakeVariant(locked)}, check: func(args []any) {
			if !reflect.DeepEqual(args, []any{"org.freedesktop.Secret.Collection", "Locked"}) {
				t.Error("wrong collection Locked property")
			}
		}},
	}
}
func secretItemPrefix(t *testing.T, provider string) []secretStep {
	t.Helper()
	return append(secretPrefix(t, false),
		secretStep{path: testCollection, method: "org.freedesktop.Secret.Collection.SearchItems", body: []any{[]dbus.ObjectPath{testItem}}, check: func(args []any) {
			want := map[string]string{"service": "com.zenloop.api-keys", "account": provider}
			if len(args) != 1 || !reflect.DeepEqual(args[0], want) {
				t.Errorf("search attributes=%v want %v", args, want)
			}
		}},
		secretStep{path: testItem, method: "org.freedesktop.DBus.Properties.Get", body: []any{dbus.MakeVariant(false)}, check: func(args []any) {
			if !reflect.DeepEqual(args, []any{"org.freedesktop.Secret.Item", "Locked"}) {
				t.Error("wrong item Locked property")
			}
		}},
	)
}
func sessionStep() secretStep {
	return secretStep{path: secretRoot, method: "org.freedesktop.Secret.Service.OpenSession", body: []any{dbus.MakeVariant(""), testSession}}
}
func closeStep() secretStep {
	return secretStep{path: testSession, method: "org.freedesktop.Secret.Session.Close"}
}

func TestSecretServiceMetadataNeverReadsSecret(t *testing.T) {
	bus := newScriptBus(t, secretItemPrefix(t, "openai")...)
	value, state, err := secretKeychain(t.Context(), bus, keychainInspect, "com.zenloop.api-keys", "openai", "")
	if value != "" || state != KeychainPresent || err != nil {
		t.Fatalf("metadata state=%s error=%v", state, err)
	}
}

func TestSecretServiceReadAndStore(t *testing.T) {
	for name, op := range map[string]keychainOperation{"read": keychainRead, "authorize": keychainAuthorize} {
		t.Run(name, func(t *testing.T) {
			steps := append(secretItemPrefix(t, "openai"), sessionStep(), secretStep{path: testItem, method: "org.freedesktop.Secret.Item.GetSecret", body: []any{secretValue{Session: testSession, Value: []byte("key-A"), ContentType: "text/plain"}}}, closeStep())
			value, state, err := secretKeychain(t.Context(), newScriptBus(t, steps...), op, "com.zenloop.api-keys", "openai", "")
			if value != "key-A" || state != KeychainPresent || err != nil {
				t.Fatalf("read state=%s error=%v", state, err)
			}
		})
	}
	t.Run("replace", func(t *testing.T) {
		steps := append(secretPrefix(t, false), sessionStep(), secretStep{path: testCollection, method: "org.freedesktop.Secret.Collection.CreateItem", body: []any{testItem, dbus.ObjectPath("/")}, check: func(args []any) {
			if len(args) != 3 {
				t.Errorf("CreateItem args=%d", len(args))
				return
			}
			props, ok := args[0].(map[string]dbus.Variant)
			if !ok {
				t.Fatal("properties type")
			}
			attrs := props["org.freedesktop.Secret.Item.Attributes"].Value()
			if !reflect.DeepEqual(attrs, map[string]string{"service": "com.zenloop.api-keys", "account": "anthropic"}) {
				t.Errorf("CreateItem attributes=%v", attrs)
			}
			secret, ok := args[1].(secretValue)
			if !ok || string(secret.Value) != "key-B" || secret.Session != testSession || args[2] != true {
				t.Error("CreateItem secret/session/replace incorrect")
			}
		}}, closeStep())
		_, state, err := secretKeychain(t.Context(), newScriptBus(t, steps...), keychainStore, "com.zenloop.api-keys", "anthropic", "key-B")
		if state != KeychainPresent || err != nil {
			t.Fatalf("store state=%s error=%v", state, err)
		}
	})
}

func TestSecretServiceRejectsLocksAndPrompts(t *testing.T) {
	t.Run("collection locked", func(t *testing.T) {
		_, state, err := secretKeychain(t.Context(), newScriptBus(t, secretPrefix(t, true)...), keychainRead, "com.zenloop.api-keys", "openai", "")
		if state != KeychainLocked || err != nil {
			t.Fatalf("locked state=%s error=%v", state, err)
		}
	})
	for _, op := range []keychainOperation{keychainStore, keychainDelete} {
		t.Run(map[keychainOperation]string{keychainStore: "create prompt", keychainDelete: "delete prompt"}[op], func(t *testing.T) {
			var steps []secretStep
			if op == keychainStore {
				steps = append(secretPrefix(t, false), sessionStep(), secretStep{path: testCollection, method: "org.freedesktop.Secret.Collection.CreateItem", body: []any{dbus.ObjectPath("/"), dbus.ObjectPath("/prompt/unlock")}}, closeStep())
			} else {
				steps = append(secretItemPrefix(t, "openai"), secretStep{path: testItem, method: "org.freedesktop.Secret.Item.Delete", body: []any{dbus.ObjectPath("/prompt/unlock")}})
			}
			_, state, err := secretKeychain(t.Context(), newScriptBus(t, steps...), op, "com.zenloop.api-keys", "openai", "key")
			if state != KeychainLocked || err != nil {
				t.Fatalf("prompt state=%s error=%v", state, err)
			}
		})
	}
}

func TestSecretServiceMissingAndFailures(t *testing.T) {
	for _, op := range []keychainOperation{keychainRead, keychainDelete, keychainInspect} {
		steps := append(secretPrefix(t, false), secretStep{path: testCollection, method: "org.freedesktop.Secret.Collection.SearchItems", body: []any{[]dbus.ObjectPath{}}})
		_, state, err := secretKeychain(t.Context(), newScriptBus(t, steps...), op, "com.zenloop.api-keys", "openai", "")
		if state != KeychainMissing || err != nil {
			t.Fatalf("missing state=%s error=%v", state, err)
		}
	}
	for _, tc := range []struct {
		name  string
		state KeychainState
	}{
		{"org.freedesktop.DBus.Error.AccessDenied", KeychainDenied},
		{"org.freedesktop.DBus.Error.NoReply", KeychainUnavailable},
		{"org.freedesktop.Secret.Error.IsLocked", KeychainLocked},
	} {
		bus := newScriptBus(t, secretStep{path: secretRoot, method: "org.freedesktop.Secret.Service.ReadAlias", err: dbus.Error{Name: tc.name, Body: []any{"PRIVATE-KEY"}}})
		value, state, err := secretKeychain(t.Context(), bus, keychainInspect, "com.zenloop.api-keys", "openai", "")
		if value != "" || state != tc.state || err != nil {
			t.Fatalf("failure state=%s error=%v", state, err)
		}
	}
}

func TestSecretBusHandshakeDeadlineClosesSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "zenbus-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "bus")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+socket)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	t.Cleanup(cancel)
	result := make(chan error, 1)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		bus, err := openSecretBus(ctx)
		if bus != nil {
			bus.close()
		}
		result <- err
	}()
	t.Cleanup(func() { cancel(); _ = listener.Close(); <-workerDone })
	_ = listener.(*net.UnixListener).SetDeadline(time.Now().Add(3 * time.Second))
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(conn, make([]byte, 7)); err != nil {
		t.Fatalf("auth handshake never started: %v", err)
	}
	// Do not answer AUTH; cancellation must close the authenticated transport setup.
	if n, err := io.Copy(io.Discard, conn); err != nil || n != 0 {
		t.Fatalf("socket not closed after deadline: %d %v", n, err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("deadline identity lost: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("authentication remained blocked after deadline")
	}
}

type waitingSecretBus struct {
	entered chan struct{}
	release chan struct{}
	calls   int
}

func (b *waitingSecretBus) close() {}
func (b *waitingSecretBus) call(ctx context.Context, _ dbus.ObjectPath, _ string, _ ...any) ([]any, error) {
	b.calls++
	if b.calls == 1 {
		close(b.entered)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-b.release:
		return nil, errors.New("fixture released")
	}
}

func TestSecretServiceCancellationStopsOperation(t *testing.T) {
	old := keychainBackend
	bus := &waitingSecretBus{entered: make(chan struct{}), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	workerDone := make(chan struct{})
	t.Cleanup(func() { cancel(); close(bus.release); <-workerDone; keychainBackend = old })
	keychainBackend = func(ctx context.Context, op keychainOperation, _, provider, key string) (string, KeychainState, error) {
		return secretKeychain(ctx, bus, op, "com.zenloop.api-keys", provider, key)
	}
	result := make(chan error, 1)
	go func() {
		defer close(workerDone)
		key, err := (Config{Source: Keychain, Store: KeychainStore("com.zenloop.api-keys")}).Resolve(ctx, "openai")
		if key != "" {
			result <- errors.New("canceled read returned key")
			return
		}
		result <- err
	}()
	select {
	case <-bus.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("D-Bus operation did not start")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel identity lost: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("D-Bus operation ignored cancellation")
	}
	if bus.calls != 1 {
		t.Fatalf("operation continued after cancellation: %d calls", bus.calls)
	}
}
