package credential

import (
	"context"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/godbus/dbus/v5"
)

const secretService = "org.freedesktop.secrets"
const secretRoot dbus.ObjectPath = "/org/freedesktop/secrets"

type secretBus interface {
	call(context.Context, dbus.ObjectPath, string, ...any) ([]any, error)
	close()
}

type nativeSecretBus struct{ conn *dbus.Conn }

func (b nativeSecretBus) call(ctx context.Context, path dbus.ObjectPath, method string, args ...any) ([]any, error) {
	call := b.conn.Object(secretService, path).CallWithContext(ctx, method, 0, args...)
	return call.Body, call.Err
}
func (b nativeSecretBus) close() { _ = b.conn.Close() }

// openSecretBus uses only an existing local Unix session bus. It never launches a
// bus daemon or connects to a remote address; connection setup honors the context.
func openSecretBus(ctx context.Context) (secretBus, error) {
	address := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	var socket string
	for _, entry := range strings.Split(address, ";") {
		if !strings.HasPrefix(entry, "unix:") {
			continue
		}
		for _, field := range strings.Split(strings.TrimPrefix(entry, "unix:"), ",") {
			name, value, ok := strings.Cut(field, "=")
			if !ok {
				continue
			}
			decoded, err := url.PathUnescape(value)
			if err != nil {
				continue
			}
			if name == "path" {
				socket = decoded
				break
			}
			if name == "abstract" {
				socket = "\x00" + decoded
				break
			}
		}
		if socket != "" {
			break
		}
	}
	if socket == "" {
		return nil, errors.New("local session bus unavailable")
	}
	dialer := net.Dialer{}
	socketConn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	conn, err := dbus.NewConn(socketConn, dbus.WithContext(ctx))
	if err != nil {
		_ = socketConn.Close()
		return nil, err
	}
	if err = conn.Auth(nil); err == nil {
		err = conn.Hello()
	}
	if err != nil {
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return nativeSecretBus{conn}, nil
}

func secretErrorState(err error) KeychainState {
	var busError dbus.Error
	if errors.As(err, &busError) {
		if strings.HasSuffix(busError.Name, ".IsLocked") {
			return KeychainLocked
		}
		if strings.HasSuffix(busError.Name, ".AccessDenied") || strings.HasSuffix(busError.Name, ".AuthFailed") {
			return KeychainDenied
		}
	}
	return KeychainUnavailable
}

func secretReply(ctx context.Context, bus secretBus, path dbus.ObjectPath, method string, args []any, dest ...any) error {
	body, err := bus.call(ctx, path, method, args...)
	if err != nil {
		return err
	}
	return dbus.Store(body, dest...)
}

func secretLocked(ctx context.Context, bus secretBus, path dbus.ObjectPath, iface string) (bool, error) {
	var value dbus.Variant
	if err := secretReply(ctx, bus, path, "org.freedesktop.DBus.Properties.Get", []any{iface, "Locked"}, &value); err != nil {
		return false, err
	}
	locked, ok := value.Value().(bool)
	if !ok {
		return false, errors.New("invalid locked property")
	}
	return locked, nil
}

type secretValue struct {
	Session     dbus.ObjectPath
	Parameters  []byte
	Value       []byte
	ContentType string
}

func secretKeychain(ctx context.Context, bus secretBus, op keychainOperation, serviceName, provider, key string) (string, KeychainState, error) {
	if op == keychainAuthorize {
		op = keychainRead
	}
	var collection dbus.ObjectPath
	if err := secretReply(ctx, bus, secretRoot, "org.freedesktop.Secret.Service.ReadAlias", []any{"default"}, &collection); err != nil {
		return "", secretErrorState(err), nil
	}
	if collection == "/" || !collection.IsValid() {
		return "", KeychainUnavailable, nil
	}
	locked, err := secretLocked(ctx, bus, collection, "org.freedesktop.Secret.Collection")
	if err != nil {
		return "", secretErrorState(err), nil
	}
	if locked {
		return "", KeychainLocked, nil
	}
	attrs := map[string]string{"service": serviceName, "account": provider}
	if op == keychainStore {
		return secretStore(ctx, bus, collection, attrs, provider, key)
	}
	var items []dbus.ObjectPath
	if err = secretReply(ctx, bus, collection, "org.freedesktop.Secret.Collection.SearchItems", []any{attrs}, &items); err != nil {
		return "", secretErrorState(err), nil
	}
	if len(items) == 0 {
		return "", KeychainMissing, nil
	}
	if len(items) != 1 || !items[0].IsValid() {
		return "", KeychainUnavailable, nil
	}
	item := items[0]
	locked, err = secretLocked(ctx, bus, item, "org.freedesktop.Secret.Item")
	if err != nil {
		return "", secretErrorState(err), nil
	}
	if locked {
		return "", KeychainLocked, nil
	}
	if op == keychainInspect {
		return "", KeychainPresent, nil
	}
	if op == keychainDelete {
		var prompt dbus.ObjectPath
		if err = secretReply(ctx, bus, item, "org.freedesktop.Secret.Item.Delete", nil, &prompt); err != nil {
			return "", secretErrorState(err), nil
		}
		if prompt != "/" {
			return "", KeychainLocked, nil
		}
		return "", KeychainMissing, nil
	}
	session, err := secretSession(ctx, bus)
	if err != nil {
		return "", secretErrorState(err), nil
	}
	defer bus.call(ctx, session, "org.freedesktop.Secret.Session.Close")
	var secret secretValue
	if err = secretReply(ctx, bus, item, "org.freedesktop.Secret.Item.GetSecret", []any{session}, &secret); err != nil {
		return "", secretErrorState(err), nil
	}
	if secret.Session != session || len(secret.Parameters) != 0 {
		return "", KeychainUnavailable, nil
	}
	value, err := Validate(string(secret.Value))
	if err != nil {
		return "", KeychainUnavailable, err
	}
	return value, KeychainPresent, nil
}

func secretSession(ctx context.Context, bus secretBus) (dbus.ObjectPath, error) {
	var output dbus.Variant
	var session dbus.ObjectPath
	if err := secretReply(ctx, bus, secretRoot, "org.freedesktop.Secret.Service.OpenSession", []any{"plain", dbus.MakeVariant("")}, &output, &session); err != nil {
		return "", err
	}
	if session == "/" || !session.IsValid() {
		return "", errors.New("invalid secret session")
	}
	return session, nil
}

func secretStore(ctx context.Context, bus secretBus, collection dbus.ObjectPath, attrs map[string]string, provider, key string) (string, KeychainState, error) {
	session, err := secretSession(ctx, bus)
	if err != nil {
		return "", secretErrorState(err), nil
	}
	defer bus.call(ctx, session, "org.freedesktop.Secret.Session.Close")
	props := map[string]dbus.Variant{
		"org.freedesktop.Secret.Item.Label":      dbus.MakeVariant("Zenloop " + provider),
		"org.freedesktop.Secret.Item.Attributes": dbus.MakeVariant(attrs),
	}
	secret := secretValue{Session: session, Parameters: []byte{}, Value: []byte(key), ContentType: "text/plain"}
	var item, prompt dbus.ObjectPath
	if err = secretReply(ctx, bus, collection, "org.freedesktop.Secret.Collection.CreateItem", []any{props, secret, true}, &item, &prompt); err != nil {
		return "", secretErrorState(err), nil
	}
	if prompt != "/" {
		return "", KeychainLocked, nil
	}
	if item == "/" || !item.IsValid() {
		return "", KeychainUnavailable, nil
	}
	return "", KeychainPresent, nil
}
