//go:build darwin || linux

package broker

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	valkey "github.com/valkey-io/valkey-go"
)

type valkeyProcess struct {
	cmd    *exec.Cmd
	client valkey.Client
	lock   *os.File
	socket string
	exited chan struct{}
}

func secureDir(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 || !ok || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("private owner-only directory required: %s", path)
	}
	return nil
}

func acquireLock(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, fmt.Errorf("Zenloop Code Message Broker data directory already in use: %w", err)
	}
	return file, nil
}

func connectValkey(socket string) (valkey.Client, error) {
	return valkey.NewClient(valkey.ClientOption{InitAddress: []string{socket}, ForceSingleClient: true, AlwaysPipelining: true, DisableRetry: true, DisableCache: true, PipelineMultiplex: -1, RingScaleEachConn: 8, ReadBufferEachConn: 16 << 10, WriteBufferEachConn: 16 << 10, BlockingPoolSize: 1,
		DialCtxFn: func(ctx context.Context, s string, d *net.Dialer, _ *tls.Config) (net.Conn, error) {
			return d.DialContext(ctx, "unix", s)
		}})
}

func startValkey(ctx context.Context, c Config) (*valkeyProcess, error) {
	if err := secureDir(c.DataDir); err != nil {
		return nil, err
	}
	lock, err := acquireLock(filepath.Join(c.DataDir, "service.lock"))
	if err != nil {
		return nil, err
	}
	p := &valkeyProcess{lock: lock, socket: filepath.Join(c.DataDir, "v.sock"), exited: make(chan struct{})}
	fail := func(err error) (*valkeyProcess, error) {
		if p.cmd != nil && p.cmd.Process != nil {
			p.cmd.Process.Kill()
			<-p.exited
		}
		if p.client != nil {
			p.client.Close()
		}
		lock.Close()
		return nil, err
	}
	if info, e := os.Lstat(p.socket); e == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fail(fmt.Errorf("refusing non-socket Valkey path: %s", p.socket))
		}
		client, e := connectValkey(p.socket)
		if e == nil {
			p.client = client
			if err = p.verify(ctx, c); err != nil {
				return fail(err)
			}
			return p, nil
		}
		if client != nil {
			client.Close()
		}
		if err = os.Remove(p.socket); err != nil {
			return fail(err)
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return fail(e)
	}
	p.cmd = exec.Command(c.ValkeyBinary, "--port", "0", "--unixsocket", p.socket, "--unixsocketperm", "600", "--dir", c.DataDir, "--save", "", "--appendonly", "yes", "--appendfsync", "always", "--no-appendfsync-on-rewrite", "no", "--daemonize", "no")
	if err = p.cmd.Start(); err != nil {
		return fail(err)
	}
	go func() { _ = p.cmd.Wait(); close(p.exited) }()
	// Startup retries establish readiness; steady-state delivery never polls.
	ready, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	for {
		p.client, err = connectValkey(p.socket)
		if err == nil {
			break
		}
		if p.client != nil {
			p.client.Close()
			p.client = nil
		}
		select {
		case <-ready.Done():
			return fail(fmt.Errorf("Valkey readiness: %w", ready.Err()))
		case <-p.exited:
			return fail(fmt.Errorf("Valkey exited before readiness"))
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err = p.verify(ctx, c); err != nil {
		return fail(err)
	}
	return p, nil
}

func (p *valkeyProcess) verify(ctx context.Context, c Config) error {
	values, err := p.client.Do(ctx, p.client.B().ConfigGet().Parameter("dir", "port", "unixsocket", "appendonly", "appendfsync", "no-appendfsync-on-rewrite").Build()).AsStrMap()
	if err != nil {
		return err
	}
	canonicalDir, err := filepath.EvalSymlinks(c.DataDir)
	if err != nil {
		return err
	}
	if values["dir"] != canonicalDir || values["port"] != "0" || values["unixsocket"] != p.socket || values["appendonly"] != "yes" || values["appendfsync"] != "always" || values["no-appendfsync-on-rewrite"] != "no" {
		return fmt.Errorf("private Valkey configuration mismatch")
	}
	return nil
}

func prepareSocket(path string) error {
	if err := secureDir(filepath.Dir(path)); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing non-socket path: %s", path)
	}
	conn, err := net.DialTimeout("unix", path, 100*time.Millisecond)
	if err == nil {
		conn.Close()
		return fmt.Errorf("socket already serves another process: %s", path)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("socket owner mismatch")
	}
	return os.Remove(path)
}

func (p *valkeyProcess) stop(ctx context.Context) error {
	_ = p.client.Do(ctx, p.client.B().Shutdown().Nosave().Build()).Error()
	p.client.Close()
	if p.cmd != nil {
		select {
		case <-p.exited:
		case <-ctx.Done():
			_ = p.cmd.Process.Kill()
			<-p.exited
		}
	}
	return p.lock.Close()
}
