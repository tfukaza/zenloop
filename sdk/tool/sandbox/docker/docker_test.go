package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/runner"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestDockerHelper(t *testing.T) {
	dir := os.Getenv("ZENLOOP_DOCKER_HELPER")
	if dir == "" {
		return
	}
	var args []string
	for i, arg := range os.Args {
		if arg == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	if len(args) > 0 && args[0] == "--host" {
		_ = os.WriteFile(filepath.Join(dir, "config"), []byte(args[3]), 0600)
		args = args[4:]
	}
	line, _ := json.Marshal(args)
	log, _ := os.OpenFile(filepath.Join(dir, "log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	_, _ = log.Write(append(line, '\n'))
	_ = log.Close()
	switch args[0] {
	case "context":
		fmt.Print("unix:///tmp/fake-docker.sock")
	case "info":
		fmt.Print(`{"MemoryLimit":true,"SwapLimit":true,"CpuCfsPeriod":true,"CpuCfsQuota":true,"PidsLimit":true,"SecurityOptions":["name=seccomp,profile=builtin"]}`)
	case "image":
		fmt.Print("sha256:" + strings.Repeat("a", 64))
	case "create":
		if _, err := os.Stat(filepath.Join(dir, "block-create")); err == nil {
			conn, err := net.Dial("unix", filepath.Join(dir, "events.sock"))
			if err != nil {
				os.Exit(2)
			}
			_, _ = conn.Write([]byte("ready"))
			_ = conn.Close()
			<-time.After(time.Hour)
		}
	case "start":
		if runner.Run(context.Background(), os.Stdin, os.Stdout, false) != nil {
			os.Exit(2)
		}
	case "rm":
		if _, err := os.Stat(filepath.Join(dir, "notify-rm")); err == nil {
			conn, err := net.Dial("unix", filepath.Join(dir, "events.sock"))
			if err != nil {
				os.Exit(2)
			}
			_, _ = conn.Write([]byte("removed"))
			if _, err := os.Stat(filepath.Join(dir, "block-rm")); err == nil {
				var release [1]byte
				_, _ = conn.Read(release[:])
			}
			_ = conn.Close()
		}
	default:
		os.Exit(2)
	}
	os.Exit(0)
}

func fakeDocker(t *testing.T) (string, string) {
	t.Helper()
	// Endpoint discovery reads these; the host's Docker settings must not reach the fake.
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	dir, err := os.MkdirTemp("", "zld-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	script := filepath.Join(dir, "docker")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nZENLOOP_DOCKER_HELPER="+quote(dir)+" exec "+quote(binary)+" -test.run='^TestDockerHelper$' -- \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return script, dir
}

func TestDockerLifecycleAndFixedPolicy(t *testing.T) {
	pythonAvailable(t)
	binary, dir := fakeDocker(t)
	e, err := sandbox.New(sandbox.Config{Backend: testDocker(t, Config{DiscoverEndpoint: true, Image: "trusted", DockerPath: binary})})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	data, err := e.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, json.RawMessage(`{"code":"from zenloop_tools import tools; assert tools.list()==[]; print('container result')"}`))
	if err != nil || !strings.Contains(string(data.Data), "container result") {
		t.Fatalf("%v %v", data, err)
	}
	log, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pull=never", "--log-driver=none", "bind-recursive=disabled", `["rm","--force","zenloop-`} {
		if !strings.Contains(string(log), required) {
			t.Fatalf("missing %s in %s", required, log)
		}
	}
	if strings.Contains(string(log), "docker.sock") || strings.Contains(string(log), "--privileged") {
		t.Fatalf("unsafe arguments: %s", log)
	}
}

func TestDockerCancellationDuringCreateRemovesContainer(t *testing.T) {
	binary, dir := fakeDocker(t)
	if err := os.WriteFile(filepath.Join(dir, "block-create"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "events.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	e, err := sandbox.New(sandbox.Config{Backend: testDocker(t, Config{DiscoverEndpoint: true, Image: "trusted", DockerPath: binary})})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := e.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, json.RawMessage(`{"code":"print('never')"}`))
		done <- err
	}()
	ready := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			_ = conn.Close()
			close(ready)
		}
	}()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("create did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled create succeeded")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cleanup did not complete")
	}
	log, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil || !strings.Contains(string(log), `["rm","--force","zenloop-`) {
		t.Fatalf("missing cleanup: %s %v", log, err)
	}
}

func testDocker(t *testing.T, c Config) *Backend {
	t.Helper()
	backend, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return backend
}

func TestDockerConfigurationAndMissingExecutable(t *testing.T) {
	for _, c := range []Config{{}, {Image: "x", CPUs: -1}, {Image: "x", MemoryBytes: -1}, {Image: "x", PIDs: -1}} {
		if _, err := New(c); err == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
	backend, err := New(Config{DiscoverEndpoint: true, Image: "missing", DockerPath: "/does/not/exist"})
	if err != nil {
		t.Fatal(err)
	}
	executor, err := sandbox.New(sandbox.Config{Backend: backend})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	data, err := executor.CodeTool().Execute(tool.Context{Context: t.Context(), Files: files}, json.RawMessage(`{"code":"print('no fallback')"}`))
	if err == nil || data.Data != nil {
		t.Fatalf("missing Docker did not fail closed: %v %v", data, err)
	}
}

func TestDockerStartCancellationCleansUpWithoutClose(t *testing.T) {
	binary, dir := fakeDocker(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "events.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for _, marker := range []string{"notify-rm", "block-rm"} {
		if err = os.WriteFile(filepath.Join(dir, marker), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	backend := testDocker(t, Config{DiscoverEndpoint: true, Image: "fixture", DockerPath: binary})
	process, err := backend.Start(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = process.Close(cleanup)
	})
	cancel()
	if err = listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatalf("cancellation did not remove container: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var notified [7]byte
	if _, err = io.ReadFull(conn, notified[:]); err != nil || string(notified[:]) != "removed" {
		t.Fatalf("rm notification: %q %v", notified, err)
	}
	short, stopWaiting := context.WithCancel(t.Context())
	stopWaiting()
	closed := make(chan error, 1)
	go func() { closed <- process.Close(short) }()
	select {
	case err := <-closed:
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "zenloop-") {
			t.Fatalf("Close deadline or resource identity lost: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close ignored its own canceled wait context")
	}
	_ = conn.Close()
	cleanup, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	for range 2 {
		if err = process.Close(cleanup); err != nil {
			t.Fatal(err)
		}
	}
	log, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(log), `["rm","--force",`) != 1 {
		t.Fatalf("cleanup calls: %s", log)
	}
	config, err := os.ReadFile(filepath.Join(dir, "config"))
	if err != nil || len(config) == 0 {
		t.Fatalf("Docker config directory not observed: %q %v", config, err)
	}
	if _, err = os.Stat(string(config)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Docker config remains: %v", err)
	}
}

func pythonAvailable(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("Python 3 is required")
	}
}
