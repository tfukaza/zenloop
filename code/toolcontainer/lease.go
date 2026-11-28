//go:build linux || darwin

package toolcontainer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

var managedName = regexp.MustCompile("^zlc-(tools|mcp)-[a-z2-7]{26}$")

func leaseDir(endpoint string) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "zenloop", "tool-container-leases", endpoint)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

func lockLease(path string, create bool) (*os.File, error) {
	if create {
		tmp, err := os.CreateTemp(filepath.Dir(path), ".lease-")
		if err != nil {
			return nil, err
		}
		defer os.Remove(tmp.Name())
		if err := unix.Flock(int(tmp.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			_ = tmp.Close()
			return nil, err
		}
		if err := os.Link(tmp.Name(), path); err != nil {
			_ = tmp.Close()
			return nil, err
		}
		return tmp, nil
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	lease := os.NewFile(uintptr(fd), path)
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lease.Close()
		return nil, err
	}
	return lease, nil
}

func (m *Manager) reap(ctx context.Context, config string) error {
	items, err := os.ReadDir(m.leases)
	if err != nil {
		return err
	}
	for _, item := range items {
		name := item.Name()
		if !managedName.MatchString(name) {
			continue
		}
		path := filepath.Join(m.leases, name)
		lease, err := lockLease(path, false)
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		err = m.removeExisting(ctx, config, name)
		if errors.Is(err, os.ErrNotExist) {
			info, statErr := lease.Stat()
			// Docker may still be creating the container after losing its launcher.
			if statErr == nil && time.Since(info.ModTime()) < 30*time.Second {
				_ = lease.Close()
				continue
			}
			err = nil
		}
		if err == nil && strings.HasPrefix(name, "zlc-mcp-") {
			err = m.removeConnectorNetwork(ctx, config, name)
		}
		if err == nil {
			_ = os.Remove(path)
		}
		_ = lease.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) remove(ctx context.Context, config, name string) error {
	err := m.removeExisting(ctx, config, name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (m *Manager) removeExisting(ctx context.Context, config, name string) error {
	for {
		out, err := m.command(ctx, config, "container", "inspect", "--format", "{{json .}}", name).CombinedOutput()
		if err != nil {
			if absentContainer(out) {
				return os.ErrNotExist
			}
			return fmt.Errorf("inspect managed tool container %s: %w", name, err)
		}
		var container struct {
			ID     string
			Config struct{ Labels map[string]string }
		}
		if json.Unmarshal(out, &container) != nil || container.ID == "" || container.Config.Labels["io.zenloop.managed"] != "tools" {
			return fmt.Errorf("container %s is missing its Zenloop ownership label", name)
		}
		out, err = m.command(ctx, config, "rm", "-f", container.ID).CombinedOutput()
		switch {
		case err == nil || absentContainer(out):
			return nil
		case !strings.Contains(string(out), "removal of container"):
			return fmt.Errorf("remove managed tool container %s: %w", name, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func absentContainer(out []byte) bool {
	return strings.Contains(string(out), "No such container") || strings.Contains(string(out), "No such object")
}
