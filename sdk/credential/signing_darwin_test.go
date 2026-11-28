//go:build darwin && cgo

package credential_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSignedKeychainContinuity(t *testing.T) {
	if os.Getenv("ZENLOOP_SIGNING_TESTS") != "1" {
		t.Skip("set ZENLOOP_SIGNING_TESTS=1 and ZENLOOP_SIGN_IDENTITY to test isolated keychain access across signed builds")
	}
	identity := os.Getenv("ZENLOOP_SIGN_IDENTITY")
	if strings.TrimSpace(identity) == "" || strings.TrimSpace(identity) == "-" {
		t.Fatal("ZENLOOP_SIGN_IDENTITY must select a persistent code-signing certificate")
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	provider := "test-signing-" + hex.EncodeToString(random[:])
	dir := t.TempDir()
	source := filepath.Join(dir, "probe.go")
	if err := os.WriteFile(source, []byte(signingProbe), 0600); err != nil {
		t.Fatal(err)
	}
	build := func(marker, signer string) string {
		t.Helper()
		binary := filepath.Join(dir, "probe-"+marker)
		signingCommand(t, 2*time.Minute, "go", "build", "-o", binary, "-ldflags", "-X main.buildMarker="+marker, source)
		signingCommand(t, time.Minute, "codesign", "--force", "--sign", signer, "--identifier", "com.zenloop.signing-test", "--timestamp=none", binary)
		signingCommand(t, time.Minute, "codesign", "--verify", "--strict", binary)
		return binary
	}
	creator := build("A", identity)
	updated := build("B", identity)
	unrelated := build("C", "-")
	creatorBytes, err := os.ReadFile(creator)
	if err != nil {
		t.Fatal(err)
	}
	updatedBytes, err := os.ReadFile(updated)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(creatorBytes, updatedBytes) {
		t.Fatal("update fixture did not change executable bytes")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if output, err := exec.CommandContext(ctx, creator, "delete", provider).CombinedOutput(); err != nil {
			t.Errorf("remove isolated signing entry: %v\n%s", err, output)
		}
	})
	signingCommand(t, 15*time.Second, creator, "store", provider)
	signingCommand(t, 15*time.Second, updated, "read", provider)
	signingCommand(t, 15*time.Second, unrelated, "denied", provider)
}

func signingCommand(t *testing.T, timeout time.Duration, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOOS=darwin", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s failed: %v\n%s", filepath.Base(name), err, output)
	}
}

const signingProbe = `package main

import (
    "context"
    "errors"
    "fmt"
    "os"
    "time"

    "github.com/tfukaza/zenloop/sdk/credential"
)

var buildMarker string

func main() {
    ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()
    provider := os.Args[2]
    var err error
    switch os.Args[1] {
    case "store":
        err = credential.KeychainStore("com.zenloop.api-keys").Store(ctx, provider, "isolated-signing-fixture")
    case "delete":
        err = credential.KeychainStore("com.zenloop.api-keys").Delete(ctx, provider)
    case "read":
        var key string
        key, err = (credential.Config{Source: credential.Keychain, Store: credential.KeychainStore("com.zenloop.api-keys")}).Resolve(ctx, provider)
        if err == nil && key != "isolated-signing-fixture" {
            err = errors.New("isolated fixture value changed")
        }
    case "denied":
        _, readErr := (credential.Config{Source: credential.Keychain, Store: credential.KeychainStore("com.zenloop.api-keys")}).Resolve(ctx, provider)
        var access *credential.KeychainError
        if !errors.As(readErr, &access) || access.State != credential.KeychainDenied {
            err = errors.New("unrelated signing identity was not denied")
        }
    default:
        err = errors.New("unknown fixture operation")
    }
    if err != nil {
        fmt.Fprintln(os.Stderr, err)
        os.Exit(1)
    }
    fmt.Println(buildMarker)
}
`
