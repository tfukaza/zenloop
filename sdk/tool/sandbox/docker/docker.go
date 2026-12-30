// Package docker provides an explicitly imported local Docker isolation adapter.
package docker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
)

// Config configures the local Docker backend. Image must already exist
// locally. Zero limits select one CPU, 512 MiB memory, and 64 processes.
type Config struct {
	Image            string
	DockerPath       string
	Endpoint         string
	DiscoverEndpoint bool
	CPUs             int
	MemoryBytes      int64
	PIDs             int
}

// Backend starts disposable local containers. Use New to construct
// it; reuse it for concurrent invocations. It keeps no live containers between calls.
type Backend struct {
	config   Config
	id       string
	initMu   chan struct{}
	endpoint string
	imageID  string
}

// New snapshots Docker policy without starting processes or daemon I/O.
func New(c Config) (*Backend, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("Docker sandbox supports Linux and macOS")
	}
	if strings.TrimSpace(c.Image) == "" {
		return nil, fmt.Errorf("sandbox image is required")
	}
	if c.DockerPath == "" {
		c.DockerPath = "docker"
	}
	if c.CPUs == 0 {
		c.CPUs = 1
	}
	if c.MemoryBytes == 0 {
		c.MemoryBytes = 512 << 20
	}
	if c.PIDs == 0 {
		c.PIDs = 64
	}
	if c.CPUs < 1 || c.MemoryBytes < 1 || c.PIDs < 1 {
		return nil, fmt.Errorf("Docker sandbox limits must be positive")
	}
	return &Backend{config: c, id: rand.Text(), initMu: make(chan struct{}, 1)}, nil
}

func (d *Backend) initialize(ctx context.Context, configDir string) error {
	select {
	case d.initMu <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-d.initMu }()
	if d.imageID != "" {
		return nil
	}
	endpoint := d.config.Endpoint
	if endpoint == "" && d.config.DiscoverEndpoint {
		endpoint = os.Getenv("DOCKER_HOST")
	}
	if d.config.Endpoint == "" && d.config.DiscoverEndpoint && (endpoint == "" || os.Getenv("DOCKER_CONTEXT") != "") {
		cmd := exec.CommandContext(ctx, d.config.DockerPath, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
		b, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("cannot resolve local Docker endpoint")
		}
		endpoint = strings.TrimSpace(string(b))
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "unix" || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/") {
		return fmt.Errorf("sandbox requires a local Unix Docker endpoint")
	}
	d.endpoint = endpoint
	info, err := d.command(ctx, configDir, "info", "--format", "{{json .}}").Output()
	if err != nil {
		return fmt.Errorf("Docker daemon unavailable")
	}
	var support struct {
		MemoryLimit, SwapLimit, CpuCfsPeriod, CpuCfsQuota, PidsLimit bool
		SecurityOptions                                              []string
	}
	if json.Unmarshal(info, &support) != nil {
		return fmt.Errorf("invalid Docker security capabilities")
	}
	seccomp := false
	for _, option := range support.SecurityOptions {
		seccomp = seccomp || strings.HasPrefix(option, "name=seccomp,") && !strings.Contains(option, "unconfined")
	}
	if !support.MemoryLimit || !support.SwapLimit || !support.CpuCfsPeriod || !support.CpuCfsQuota || !support.PidsLimit || !seccomp {
		return fmt.Errorf("Docker daemon lacks required resource limits or seccomp")
	}
	b, err := d.command(ctx, configDir, "image", "inspect", "--format", "{{.Id}}", d.config.Image).Output()
	if err != nil {
		return fmt.Errorf("sandbox image is unavailable; build or pull it explicitly")
	}
	id := strings.TrimSpace(string(b))
	if !strings.HasPrefix(id, "sha256:") || len(id) != 71 {
		return fmt.Errorf("invalid sandbox image ID")
	}
	d.imageID = id
	return nil
}

var _ sandbox.Backend = (*Backend)(nil)

// Start launches the matching zenloop-sandbox runner inside a fresh container.
func (d *Backend) Start(ctx context.Context, workspace string) (process sandbox.Process, err error) {
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = errors.Join(ctx.Err(), err)
		}
	}()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	configDir, err := os.MkdirTemp("", "zenloop-docker-")
	if err != nil {
		return nil, err
	}
	p := &dockerProcess{backend: d, configDir: configDir, cleanupDone: make(chan struct{})}
	defer func() {
		if err != nil {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer stop()
			err = errors.Join(err, p.Close(cleanup))
		}
	}()
	if err = d.initialize(ctx, configDir); err != nil {
		return nil, err
	}
	p.name = "zenloop-" + strings.ToLower(rand.Text())
	uid, gid := os.Getuid(), os.Getgid()
	if uid <= 0 {
		uid, gid = 65532, 65532
	}
	args := []string{"create", "--name", p.name, "--label", "zenloop.backend=" + d.id, "--interactive", "--pull=never", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--user", fmt.Sprintf("%d:%d", uid, gid), "--cpus", strconv.Itoa(d.config.CPUs), "--memory", strconv.FormatInt(d.config.MemoryBytes, 10), "--memory-swap", strconv.FormatInt(d.config.MemoryBytes, 10), "--pids-limit", strconv.Itoa(d.config.PIDs), "--tmpfs", "/tmp:rw,nosuid,nodev,size=67108864,mode=1777", "--shm-size=16777216", "--workdir=/workspace", "--log-driver=none", "--no-healthcheck", "--restart=no", "--entrypoint=/usr/local/bin/zenloop-sandbox", "--mount", mountSpec(workspace), d.imageID}
	create := d.command(ctx, configDir, args...)
	if err = create.Run(); err != nil {
		return nil, fmt.Errorf("sandbox container creation failed")
	}
	command := d.command(ctx, configDir, "start", "--attach", "--interactive", p.name)
	p.command = command
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	p.stdin = stdin
	stdout, err := command.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	p.stdout = stdout
	if err = command.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("sandbox container start failed")
	}
	p.watchStop = make(chan struct{})
	p.watchDone = make(chan struct{})
	go func() {
		defer close(p.watchDone)
		select {
		case <-ctx.Done():
			p.beginCleanup(ctx)
		case <-p.watchStop:
		}
	}()
	return p, nil
}

type dockerProcess struct {
	backend     *Backend
	configDir   string
	name        string
	command     *exec.Cmd
	stdin       io.WriteCloser
	stdout      io.ReadCloser
	cleanupOnce sync.Once
	cleanupDone chan struct{}
	cleanupErr  error
	watchStop   chan struct{}
	watchDone   chan struct{}
}

func (p *dockerProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *dockerProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *dockerProcess) Close(ctx context.Context) error {
	p.beginCleanup(ctx)
	select {
	case <-p.cleanupDone:
		return p.cleanupErr
	case <-ctx.Done():
		return fmt.Errorf("sandbox cleanup incomplete for %s: %w", p.name, ctx.Err())
	}
}

// beginCleanup owns a single bounded cleanup operation, independent of each
// caller's wait deadline. Completion includes the cancellation watcher.
func (p *dockerProcess) beginCleanup(parent context.Context) {
	p.cleanupOnce.Do(func() {
		go func() {
			defer close(p.cleanupDone)
			cleanup, stop := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
			defer stop()
			if p.watchStop != nil {
				close(p.watchStop)
				<-p.watchDone
			}
			if p.stdin != nil {
				_ = p.stdin.Close()
			}
			if p.stdout != nil {
				_ = p.stdout.Close()
			}
			if p.command != nil && p.command.Process != nil {
				_ = p.command.Process.Kill()
				_ = p.command.Wait()
			}
			if p.name != "" {
				if err := p.backend.command(cleanup, p.configDir, "rm", "--force", p.name).Run(); err != nil {
					p.cleanupErr = fmt.Errorf("sandbox cleanup failed for %s", p.name)
				}
			}
			p.cleanupErr = errors.Join(p.cleanupErr, os.RemoveAll(p.configDir))
		}()
	})
}

func (d *Backend) command(ctx context.Context, configDir string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, d.config.DockerPath, append([]string{"--host", d.endpoint, "--config", configDir}, args...)...)
	command.Env = []string{"PATH=" + os.Getenv("PATH")}
	command.WaitDelay = 250 * time.Millisecond
	return command
}

func mountSpec(dir string) string {
	var b bytes.Buffer
	writer := csv.NewWriter(&b)
	_ = writer.Write([]string{"type=bind", "src=" + dir, "dst=/workspace", "bind-recursive=disabled"})
	writer.Flush()
	return b.String()[:b.Len()-1]
}
