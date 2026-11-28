// Package toolcontainer provisions offline tool workers for Zenloop Code.
package toolcontainer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/toolcontainer/internal/protocol"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/toolworker"
)

type descriptor struct{ protocol.Tool }

func (d descriptor) Definition() tool.Definition { return d.Tool.Definition }
func (d descriptor) RequiresForeground() bool    { return d.Foreground }
func (d descriptor) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{}, errors.New("tool requires its offline worker")
}

// Manager holds immutable Docker placement approved at process startup.
type Manager struct {
	project    string
	imageID    string
	endpoint   string
	dockerPath string
	leases     string
	connectors map[string]connectorProfile
}

// ProjectDir returns the canonical workspace mounted for this placement.
func (m *Manager) ProjectDir() string { return m.project }

// ImageID returns the resolved identity of the approved image.
func (m *Manager) ImageID() string { return m.imageID }

// New validates a local Docker daemon and resolves a trusted, prebuilt image.
func New(ctx context.Context, project, image string) (*Manager, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	project, err := filepath.Abs(project)
	if err != nil {
		return nil, err
	}
	project, err = filepath.EvalSymlinks(project)
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	config, _ := os.UserConfigDir()
	for _, protected := range []string{home, config, os.Getenv("ZENLOOP_STATE_DIR"), os.Getenv("XDG_STATE_HOME")} {
		if protected != "" && within(project, canonicalProspective(protected)) {
			return nil, fmt.Errorf("offline project contains a host home, configuration or state directory")
		}
	}
	dockerPath, err := exec.LookPath("docker")
	if err != nil {
		return nil, fmt.Errorf("find Docker client: %w", err)
	}
	dockerPath, err = filepath.EvalSymlinks(dockerPath)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(dockerPath) || within(project, dockerPath) {
		return nil, fmt.Errorf("Docker client must reside outside the writable project")
	}
	endpoint := os.Getenv("DOCKER_HOST")
	if endpoint == "" || os.Getenv("DOCKER_CONTEXT") != "" {
		out, err := exec.CommandContext(ctx, dockerPath, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
		if err != nil {
			return nil, fmt.Errorf("resolve local Docker endpoint: %w", err)
		}
		endpoint = strings.TrimSpace(string(out))
	}
	if !strings.HasPrefix(endpoint, "unix:///") {
		return nil, fmt.Errorf("offline tools require a local Docker Unix endpoint")
	}
	leases, err := leaseDir(fmt.Sprintf("%x", sha256.Sum256([]byte(endpoint))))
	if err != nil {
		return nil, err
	}
	if within(project, leases) {
		return nil, fmt.Errorf("offline project contains the tool container lease directory")
	}
	m := &Manager{project: project, endpoint: endpoint, dockerPath: dockerPath, leases: leases}
	dir, err := os.MkdirTemp("", "zlc-docker-config-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	var info struct {
		OSType                                                    string
		SecurityOptions                                           []string
		MemoryLimit, SwapLimit, CPUShares, CPUCfsQuota, PidsLimit bool
	}
	out, err := m.command(ctx, dir, "info", "--format", "{{json .}}").Output()
	if err != nil || json.Unmarshal(out, &info) != nil {
		return nil, fmt.Errorf("inspect local Docker daemon")
	}
	if info.OSType != "linux" || !info.MemoryLimit || !info.SwapLimit || !info.CPUCfsQuota || !info.PidsLimit ||
		!strings.Contains(strings.Join(info.SecurityOptions, " "), "name=seccomp,profile=builtin") {
		return nil, fmt.Errorf("Docker daemon must enforce Linux seccomp and resource limits")
	}
	m.imageID, err = m.approveImage(ctx, dir, image)
	if err != nil {
		return nil, err
	}
	if err := m.reap(ctx, dir); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) approveImage(ctx context.Context, config, image string) (string, error) {
	out, err := m.command(ctx, config, "image", "inspect", "--format", "{{json .}}", "--", image).Output()
	if err != nil {
		return "", fmt.Errorf("offline tool image must exist locally")
	}
	var manifest struct {
		ID     string
		Config struct{ Volumes map[string]any }
	}
	if json.Unmarshal(out, &manifest) != nil || !strings.HasPrefix(manifest.ID, "sha256:") || len(manifest.Config.Volumes) != 0 {
		return "", fmt.Errorf("offline tool image has an invalid identity or declares volumes")
	}
	return manifest.ID, nil
}

func canonicalProspective(path string) string {
	path = filepath.Clean(path)
	if canonical, err := filepath.EvalSymlinks(path); err == nil {
		return canonical
	}
	parent := filepath.Dir(path)
	if parent == path || parent == "." {
		return path
	}
	return filepath.Join(canonicalProspective(parent), filepath.Base(path))
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (m *Manager) command(ctx context.Context, config string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, m.dockerPath, append([]string{"--host", m.endpoint, "--config", config}, args...)...)
}

// Scope retains one live tool-worker session and its Docker process.
type Scope struct {
	name        string
	manager     *Manager
	client      *toolworker.Client
	processDone <-chan struct{}
	stop        context.CancelFunc
	cleanup     func() error
	once        sync.Once
	err         error
	manifest    protocol.Catalog
	mcp         code.MCPConfig
	connectors  []mcpCatalog
}

// Start snapshots MCP inside Docker and negotiates the executable tool catalog.
func (m *Manager) Start(ctx context.Context, mcp code.MCPConfig) (_ *Scope, err error) {
	mcp, err = offlineMCP(m.project, mcp)
	if err != nil {
		return nil, err
	}
	if err := m.approveConnectors(mcp); err != nil {
		return nil, err
	}
	host, err := protocol.NewIdentity(true)
	if err != nil {
		return nil, err
	}
	worker, err := protocol.NewIdentity(false)
	if err != nil {
		return nil, err
	}
	tls, err := protocol.TLSConfig(host, worker.Certificate)
	if err != nil {
		return nil, err
	}
	config, err := os.MkdirTemp("", "zlc-docker-config-")
	if err != nil {
		return nil, err
	}
	lifetime, stop := context.WithCancel(context.Background())
	name := "zlc-tools-" + strings.ToLower(rand.Text())
	leasePath := filepath.Join(m.leases, name)
	lease, err := lockLease(leasePath, true)
	if err != nil {
		stop()
		_ = os.RemoveAll(config)
		return nil, err
	}
	var mount bytes.Buffer
	writer := csv.NewWriter(&mount)
	_ = writer.Write([]string{"type=bind", "src=" + m.project, "dst=" + protocol.Workspace, "bind-recursive=disabled"})
	writer.Flush()
	uid, gid := os.Getuid(), os.Getgid()
	if uid < 1 {
		uid, gid = 65532, 65532
	}
	args := []string{"run", "--rm", "--interactive", "--init", "--pull=never", "--name", name,
		"--label", "io.zenloop.managed=tools", "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--cpus", "2", "--memory", "1g", "--memory-swap", "1g", "--pids-limit", "128", "--log-driver", "none",
		"--user", fmt.Sprintf("%d:%d", uid, gid), "--workdir", protocol.Workspace, "--env", "HOME=/tmp",
		"--tmpfs", "/tmp:rw,nosuid,nodev,size=256m,mode=1777", "--mount", strings.TrimSuffix(mount.String(), "\n"),
		"--entrypoint", "/usr/local/bin/zlc-tool-worker", m.imageID}
	cmd := m.command(lifetime, config, args...)
	s := &Scope{name: name, stop: stop, mcp: mcp, manager: m}
	s.cleanup = func() error {
		defer os.RemoveAll(config)
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		defer lease.Close()
		if err := m.remove(cleanupCtx, config, name); err != nil {
			return err
		}
		return os.Remove(leasePath)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.Close())
		}
	}()
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	s.processDone = done
	buffer := bufio.NewReaderSize(output, protocol.BootstrapLimit)
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cancelStartup := context.AfterFunc(startup, func() { _ = input.Close(); _ = output.Close() })
	defer cancelStartup()
	var conn net.Conn
	var streamDone <-chan struct{}
	defer func() {
		if streamDone == nil {
			_ = output.Close()
			_ = input.Close()
		}
		go func() {
			if streamDone != nil {
				<-streamDone
			}
			_ = cmd.Wait()
			close(done)
		}()
	}()
	local := code.MCPConfig{Servers: make(map[string]code.MCPServerConfig)}
	for name, server := range mcp.Servers {
		if server.Connector == "" {
			local.Servers[name] = server
		}
	}
	if err := protocol.WriteBootstrap(input, protocol.Bootstrap{Worker: worker, Host: host.Certificate, MCP: local}); err != nil {
		return nil, fmt.Errorf("initialize offline tool worker: %w", err)
	}
	if err := protocol.ReadBootstrap(buffer, &s.manifest); err != nil {
		return nil, fmt.Errorf("read offline tool worker catalog: %w", err)
	}
	if s.manifest.StartupError != "" {
		return nil, fmt.Errorf("offline tool worker failed to initialize: %s", s.manifest.StartupError)
	}
	conn, streamDone = protocol.StreamConn(buffer, input)
	var dialed atomic.Bool
	dial := func(context.Context, string) (net.Conn, error) {
		if !dialed.CompareAndSwap(false, true) {
			return nil, io.EOF
		}
		return conn, nil
	}
	if !s.manifest.ScopedFiles {
		return nil, fmt.Errorf("offline worker image does not support scoped file tools")
	}
	tools := make([]tool.Tool, 0, len(s.manifest.Tools))
	for _, def := range s.manifest.Tools {
		tools = append(tools, descriptor{Tool: def})
	}
	s.client, err = toolworker.Dial(startup, toolworker.ClientConfig{
		NestedTools: protocol.ScriptTools, ScopedTools: protocol.ScopedTools, Endpoint: "passthrough:///" + protocol.WorkerName, DialContext: dial, TLS: tls, Tools: tools, MaxPayloadBytes: 8 << 20,
	})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !cancelStartup() {
		return nil, startup.Err()
	}
	s.connectors, s.cleanup, err = m.startConnectors(startup, config, mcp, s.cleanup)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Done closes when the Docker attach process exits.
func (s *Scope) Done() <-chan struct{} { return s.processDone }

// Close joins tool work and removes the container.
func (s *Scope) Close() error {
	s.once.Do(func() {
		if s.client != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = s.client.Close(ctx)
			cancel()
		}
		s.stop()
		if s.processDone != nil {
			<-s.processDone
		}
		s.err = s.cleanup()
	})
	return s.err
}
