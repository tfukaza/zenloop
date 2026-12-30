// Package toolcontainer provisions offline tool workers for ZenLoop Code.
package toolcontainer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/csv"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/internal/agentdirectory"
	"github.com/tfukaza/zenloop/code/toolcontainer/internal/protocol"
	"github.com/tfukaza/zenloop/sdk"
	mcpcatalog "github.com/tfukaza/zenloop/sdk/mcp/catalog"
	messagingtools "github.com/tfukaza/zenloop/sdk/messaging/tools"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/toolworker"
	"go.yaml.in/yaml/v3"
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

type mcpCatalog map[string]mcpcatalog.Server

func (m mcpCatalog) Server(name string) (mcpcatalog.Server, bool) {
	server, ok := m[name]
	server.Tools = slices.Clone(server.Tools)
	server.Helpers = slices.Clone(server.Helpers)
	return server, ok
}

type imageBinding struct{ tool.Tool }

func (t imageBinding) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	if ctx.Agent == nil || !ctx.Agent.Parameters.Images {
		return tool.Result{}, fmt.Errorf("image input is disabled")
	}
	return t.Tool.Execute(ctx, raw)
}

type scopeKey struct{}

// WithScope binds an already approved caller tool scope to model dispatch admission.
func WithScope(ctx context.Context, s *Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, s)
}

// FromContext returns the model caller's live tool scope.
func FromContext(ctx context.Context) *Scope {
	scope, _ := ctx.Value(scopeKey{}).(*Scope)
	return scope
}

// CheckMCP requires a borrowed session to use its owner's original MCP snapshot.
func (s *Scope) CheckMCP(manager *Manager, config code.MCPConfig) error {
	if s.manager != manager {
		return fmt.Errorf("offline child scope belongs to another placement")
	}
	config, err := offlineMCP(manager.ProjectDir(), config)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(s.mcp, config) {
		return fmt.Errorf("offline child requires the caller's MCP snapshot")
	}
	return nil
}

// Bind supplies remote implementations and keeps only application-owned control tools.
func (s *Scope) Bind(bindings code.Bindings) (code.Bindings, error) {
	remote := make(map[string]tool.Tool)
	for _, t := range s.client.Tools() {
		remote[t.Definition().Name] = t
	}
	for _, name := range protocol.FilesystemTools {
		if remote[name] == nil {
			return bindings, fmt.Errorf("offline image lacks built-in tool %q", name)
		}
	}
	for _, t := range bindings.Tools {
		switch tool.Implementation(t).(type) {
		case agentdirectory.Tool, messagingtools.SendDM, messagingtools.Publish, messagingtools.Subscribe, messagingtools.CreateChannel, messagingtools.Unsubscribe, messagingtools.ListChannels, messagingtools.PeekMessages, messagingtools.DeleteChannel:
		default:
			return bindings, fmt.Errorf("host tool %q cannot execute in offline mode", t.Definition().Name)
		}
		if remote[t.Definition().Name] != nil {
			return bindings, fmt.Errorf("offline image conflicts with host control tool")
		}
	}
	tools := slices.Clone(bindings.Tools)
	local := make(mcpCatalog, len(s.manifest.MCP))
	mcpNames := make(map[string]bool)
	memberNames := make(map[string]bool)
	for name, entry := range s.manifest.MCP {
		server := mcpcatalog.Server{Name: name, Description: entry.Description}
		for _, member := range entry.Tools {
			t := remote[member.Remote]
			if t == nil || protocol.Reserved(member.Remote) || strings.TrimSpace(member.Name) == "" || mcpNames[member.Remote] {
				return bindings, fmt.Errorf("invalid offline MCP member %q", member.Remote)
			}
			mcpNames[member.Remote], memberNames[member.Remote] = true, true
			server.Tools = append(server.Tools, mcpcatalog.Tool{Name: member.Name, Tool: t})
		}
		for _, helper := range entry.Helpers {
			t := remote[helper]
			if t == nil || protocol.Reserved(helper) || memberNames[helper] {
				return bindings, fmt.Errorf("invalid offline MCP helper %q", helper)
			}
			mcpNames[helper] = true
			server.Helpers = append(server.Helpers, t)
		}
		local[name] = server
	}
	for _, t := range s.client.Tools() {
		name := t.Definition().Name
		switch {
		case mcpNames[name]:
		case name == "view_image":
			tools = append(tools, imageBinding{t})
		case strings.HasPrefix(name, "zlc_skill_"):
		case protocol.Reserved(name) && !slices.Contains(protocol.FilesystemTools, name):
			return bindings, fmt.Errorf("reserved offline tool name %q", name)
		default:
			tools = append(tools, t)
		}
	}
	var skills []skill.Definition
	for _, item := range s.manifest.Skills {
		def := skill.Definition{Name: item.Name, Description: item.Description, Instructions: item.Instructions}
		for _, script := range item.Scripts {
			t := remote[script.Remote]
			if t == nil {
				return bindings, fmt.Errorf("offline image lacks declared skill script")
			}
			var binding tool.Tool = protocol.NamedTool{Tool: t, Name: script.Name}
			if script.Execution != (tool.ExecutionOptions{}) {
				var err error
				binding, err = tool.WithExecution(binding, script.Execution)
				if err != nil {
					return bindings, err
				}
			}
			def.Scripts = append(def.Scripts, binding)
		}
		skills = append(skills, def)
	}
	if _, err := skill.NewCatalog(skills); err != nil {
		return bindings, err
	}
	if len(skills) > 0 {
		tools = append(tools, skill.Dispatcher{})
	}
	catalog, err := mergeMCPCatalogs(append([]mcpCatalog{local}, s.connectors...))
	if err != nil {
		return bindings, err
	}
	for _, server := range catalog {
		for _, t := range tools {
			name := t.Definition().Name
			if slices.ContainsFunc(server.Tools, func(member mcpcatalog.Tool) bool { return member.Tool.Definition().Name == name }) ||
				slices.ContainsFunc(server.Helpers, func(helper tool.Tool) bool { return helper.Definition().Name == name }) {
				return bindings, fmt.Errorf("MCP tool %q conflicts with a registered tool", name)
			}
		}
	}
	bindings.Tools, bindings.Skills, bindings.MCP = tools, skills, catalog
	bindings.Sandbox = nil
	if bindings.ModelRuns != nil {
		dispatch := *bindings.ModelRuns
		execute := dispatch.Execute
		dispatch.Execute = func(ctx tool.Context, agent *sdk.Session, role code.ModelRunRole, name string, raw json.RawMessage) (tool.Result, error) {
			ctx.Context = WithScope(ctx.Context, s)
			return execute(ctx, agent, role, name, raw)
		}
		bindings.ModelRuns = &dispatch
	}
	return bindings, nil
}

func mergeMCPCatalogs(catalogs []mcpCatalog) (mcpCatalog, error) {
	merged := make(mcpCatalog)
	for _, catalog := range catalogs {
		for name, server := range catalog {
			if _, exists := merged[name]; exists {
				return nil, fmt.Errorf("duplicate managed MCP server %q", name)
			}
			merged[name] = server
		}
	}
	return merged, nil
}

func offlineMCP(project string, cfg code.MCPConfig) (code.MCPConfig, error) {
	if err := cfg.Validate(true); err != nil {
		return code.MCPConfig{}, err
	}
	config := code.MCPConfig{Servers: make(map[string]code.MCPServerConfig, len(cfg.Servers))}
	var unsupported []string
	for name, server := range cfg.Servers {
		if server.Credential != nil {
			return code.MCPConfig{}, fmt.Errorf("offline MCP server %q cannot use project-managed credentials", name)
		}
		if server.Connector != "" {
			if server.Command != "" || len(server.Args) != 0 || len(server.Env) != 0 || server.Cwd != "" || server.URL != "" || len(server.Headers) != 0 {
				return code.MCPConfig{}, fmt.Errorf("MCP server %q cannot override its connector profile", name)
			}
			config.Servers[name] = server
			continue
		}
		if server.URL != "" || len(server.Headers) != 0 {
			unsupported = append(unsupported, name)
			continue
		}
		if filepath.IsAbs(server.Cwd) {
			if !within(project, server.Cwd) {
				return code.MCPConfig{}, fmt.Errorf("offline MCP server %q cwd must be inside the project", name)
			}
			server.Cwd, _ = filepath.Rel(project, server.Cwd)
		}
		if server.Cwd != "" && !filepath.IsLocal(server.Cwd) {
			return code.MCPConfig{}, fmt.Errorf("offline MCP server %q cwd must be inside the project", name)
		}
		config.Servers[name] = server
	}
	if len(unsupported) != 0 {
		slices.Sort(unsupported)
		return code.MCPConfig{}, fmt.Errorf("offline tools do not support HTTP MCP servers %s", strings.Join(unsupported, ", "))
	}
	return config, nil
}

const gatewayTokenEnv = "ZENLOOP_MCP_GATEWAY_TOKEN"
const connectorLabel = "io.zenloop.managed=mcp-connector"

var connectorEnvName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
var connectorHostname = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]*$`)
var errGatewayConnectorBuild = errors.New("gateway-backed MCP connectors require -tags zenloop_mcp or zenloop_all")

type connectorProfile struct {
	Image            string   `yaml:"image"`
	Command          []string `yaml:"command"`
	GatewayContainer string   `yaml:"gateway_container"`
	GatewayURL       string   `yaml:"gateway_url"`
	GatewayTokenFile string   `yaml:"gateway_token_file"`
	UpstreamEnv      string   `yaml:"upstream_env"`
	CAFile           string   `yaml:"ca_file"`
}

// ValidateConnectorBuild rejects gateway placement when the host adapter is absent.
func ValidateConnectorBuild(manifest string, config code.MCPConfig) error {
	if gatewayConnectorsEnabled {
		return nil
	}
	if manifest != "" {
		return errGatewayConnectorBuild
	}
	for _, server := range config.Servers {
		if server.Connector != "" {
			return errGatewayConnectorBuild
		}
	}
	return nil
}

// LoadConnectors snapshots operator-approved profiles before the manager opens sessions.
// Gateway tokens are loaded independently when an owning scope starts.
func (m *Manager) LoadConnectors(ctx context.Context, path string) error {
	if path == "" {
		return nil
	}
	if err := ValidateConnectorBuild(path, code.MCPConfig{}); err != nil {
		return err
	}
	path, err := m.connectorFile(path)
	if err != nil {
		return fmt.Errorf("connector manifest: %w", err)
	}
	data, err := readConnectorFile(path)
	if err != nil {
		return fmt.Errorf("read connector manifest: %w", err)
	}
	var manifest struct {
		Profiles map[string]connectorProfile `yaml:"profiles"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&manifest); err != nil || decoder.Decode(new(any)) != io.EOF {
		return fmt.Errorf("invalid connector manifest")
	}
	if len(manifest.Profiles) == 0 {
		return fmt.Errorf("connector manifest requires profiles")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	config, err := os.MkdirTemp("", "zlc-docker-config-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(config)
	for _, name := range slices.Sorted(maps.Keys(manifest.Profiles)) {
		profile := manifest.Profiles[name]
		upstream, err := url.Parse(profile.GatewayURL)
		if name == "" || err != nil || upstream.Scheme != "https" || upstream.User != nil ||
			upstream.RawQuery != "" || upstream.Fragment != "" || !connectorHostname.MatchString(upstream.Hostname()) ||
			profile.Image == "" || profile.GatewayContainer == "" || len(profile.Command) == 0 || profile.Command[0] == "" ||
			!connectorEnvName.MatchString(profile.UpstreamEnv) || profile.UpstreamEnv == gatewayTokenEnv || profile.UpstreamEnv == "SSL_CERT_FILE" {
			return fmt.Errorf("invalid MCP connector profile %q", name)
		}
		if _, err := netip.ParseAddr(upstream.Hostname()); err == nil {
			return fmt.Errorf("MCP connector profile %q requires a TLS hostname", name)
		}
		profile.GatewayTokenFile, err = m.connectorFile(profile.GatewayTokenFile)
		if err != nil {
			return fmt.Errorf("MCP connector %q token file: %w", name, err)
		}
		if profile.CAFile != "" {
			profile.CAFile, err = m.connectorFile(profile.CAFile)
			if err != nil || strings.ContainsAny(profile.CAFile, ",\r\n") {
				return fmt.Errorf("MCP connector %q has an invalid CA file", name)
			}
		}
		profile.Image, err = m.approveImage(ctx, config, profile.Image)
		if err != nil {
			return fmt.Errorf("MCP connector %q: %w", name, err)
		}
		manifest.Profiles[name] = profile
	}
	m.connectors = manifest.Profiles
	return nil
}

func (m *Manager) connectorFile(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	project, err := os.Stat(m.project)
	if err != nil {
		return "", err
	}
	if err := outsideConnectorProject(path, project); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if resolved != path {
		if err := outsideConnectorProject(resolved, project); err != nil {
			return "", err
		}
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return "", fmt.Errorf("must be a regular file protected from group and public writes")
	}
	return resolved, nil
}

func outsideConnectorProject(path string, project os.FileInfo) error {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		parent, err := os.Stat(dir)
		if err != nil {
			return err
		}
		if os.SameFile(project, parent) {
			return fmt.Errorf("must be outside the writable project")
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}

func readConnectorFile(path string) ([]byte, error) {
	const limit = 64 << 10
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && len(data) > limit {
		return nil, fmt.Errorf("file exceeds 64 KiB")
	}
	return data, err
}

// ValidateMCP checks whether the project's MCP topology fits the approved placement.
func (m *Manager) ValidateMCP(config code.MCPConfig) error {
	config, err := offlineMCP(m.project, config)
	if err != nil {
		return err
	}
	return m.approveConnectors(config)
}

func (m *Manager) approveConnectors(config code.MCPConfig) error {
	if err := ValidateConnectorBuild("", config); err != nil {
		return err
	}
	seen := make(map[string]bool)
	for _, server := range config.Servers {
		if server.Connector == "" {
			continue
		}
		if _, ok := m.connectors[server.Connector]; !ok {
			return fmt.Errorf("MCP connector profile %q is not approved", server.Connector)
		}
		if seen[server.Connector] {
			return fmt.Errorf("MCP connector profile %q is selected more than once", server.Connector)
		}
		seen[server.Connector] = true
	}
	return nil
}

func (m *Manager) startConnectors(ctx context.Context, config string, requested code.MCPConfig, closeScope func() error) ([]mcpCatalog, func() error, error) {
	var catalogs []mcpCatalog
	for _, name := range slices.Sorted(maps.Keys(requested.Servers)) {
		server := requested.Servers[name]
		if server.Connector == "" {
			continue
		}
		client, closeConnector, err := m.startConnector(ctx, config, name, m.connectors[server.Connector], server.Description)
		previous := closeScope
		closeScope = func() error { return errors.Join(closeConnector(), previous()) }
		if err != nil {
			return nil, closeScope, fmt.Errorf("start MCP connector %q: %w", name, err)
		}
		connected, ok := client.Server(name)
		if !ok {
			return nil, closeScope, fmt.Errorf("connector did not publish MCP server %q", name)
		}
		catalogs = append(catalogs, mcpCatalog{name: connected})
	}
	return catalogs, closeScope, nil
}

func (m *Manager) startConnector(ctx context.Context, config, server string, profile connectorProfile, description string) (code.MCPCatalog, func() error, error) {
	noCleanup := func() error { return nil }
	tokenPath, err := m.connectorFile(profile.GatewayTokenFile)
	if err != nil {
		return nil, noCleanup, fmt.Errorf("gateway token file is unavailable")
	}
	info, err := os.Stat(tokenPath)
	if err != nil || info.Mode().Perm()&0077 != 0 {
		return nil, noCleanup, fmt.Errorf("gateway token file must be private")
	}
	raw, err := readConnectorFile(tokenPath)
	token := strings.TrimSpace(string(raw))
	if err != nil || token == "" || strings.ContainsAny(token, " \t\r\n\x00") {
		return nil, noCleanup, fmt.Errorf("gateway token is unavailable or invalid")
	}
	gateway, err := m.command(ctx, config, "container", "inspect", "--format", "{{if .State.Running}}{{.Id}}{{end}}", "--", profile.GatewayContainer).Output()
	if err != nil || len(strings.TrimSpace(string(gateway))) != 64 {
		return nil, noCleanup, fmt.Errorf("approved gateway container is not running")
	}
	gatewayID := strings.TrimSpace(string(gateway))
	name := "zlc-mcp-" + strings.ToLower(rand.Text())
	leasePath := filepath.Join(m.leases, name)
	lease, err := lockLease(leasePath, true)
	if err != nil {
		return nil, noCleanup, err
	}
	var closeClient func() error
	closeConnector := func() error {
		defer lease.Close()
		var closeErr error
		if closeClient != nil {
			closeErr = closeClient()
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := m.remove(cleanupCtx, config, name); err != nil {
			return errors.Join(closeErr, err)
		}
		if err := m.removeConnectorNetwork(cleanupCtx, config, name); err != nil {
			return errors.Join(closeErr, err)
		}
		return errors.Join(closeErr, os.Remove(leasePath))
	}
	address, err := m.connectGateway(ctx, config, name, gatewayID)
	if err != nil {
		return nil, closeConnector, err
	}
	upstream, _ := url.Parse(profile.GatewayURL)
	args := []string{"--host", m.endpoint, "--config", config, "run", "--rm", "--interactive", "--init", "--pull=never",
		"--name", name, "--label", "io.zenloop.managed=tools", "--network", name, "--dns", "127.0.0.1",
		"--add-host", upstream.Hostname() + ":" + address,
		"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--cpus", "2", "--memory", "1g", "--memory-swap", "1g", "--pids-limit", "128", "--log-driver", "none",
		"--user", "65532:65532", "--workdir", "/tmp", "--tmpfs", "/tmp:rw,nosuid,nodev,size=256m,mode=1777",
		"--env", "HOME=/tmp", "--env", gatewayTokenEnv, "--env", profile.UpstreamEnv + "=" + profile.GatewayURL}
	if profile.CAFile != "" {
		caPath, err := m.connectorFile(profile.CAFile)
		if err != nil || strings.ContainsAny(caPath, ",\r\n") {
			return nil, closeConnector, fmt.Errorf("gateway CA file is unavailable")
		}
		ca, err := readConnectorFile(caPath)
		if err != nil {
			return nil, closeConnector, fmt.Errorf("read gateway CA file: %w", err)
		}
		ca, err = connectorCA(ca)
		if err != nil {
			return nil, closeConnector, err
		}
		bundle := filepath.Join(config, name+".pem")
		if err := os.WriteFile(bundle, ca, 0444); err != nil {
			return nil, closeConnector, fmt.Errorf("prepare connector CA file: %w", err)
		}
		args = append(args, "--mount", "type=bind,src="+bundle+",dst=/zlc-gateway-ca.pem,readonly",
			"--env", "SSL_CERT_FILE=/zlc-gateway-ca.pem")
	}
	args = append(args, "--entrypoint", profile.Command[0], profile.Image)
	args = append(args, profile.Command[1:]...)
	client, closeClient, err := dialConnector(ctx, server, code.MCPServerConfig{
		Command: m.dockerPath, Args: args, Env: map[string]string{gatewayTokenEnv: token}, Description: description,
	})
	if err != nil {
		return nil, closeConnector, fmt.Errorf("stdio MCP initialization failed")
	}
	return client, closeConnector, nil
}

func connectorCA(data []byte) ([]byte, error) {
	left := bytes.TrimSpace(data)
	var ca bytes.Buffer
	invalid := fmt.Errorf("gateway CA file must contain only PEM certificates")
	for len(left) != 0 {
		if !bytes.HasPrefix(left, []byte("-----BEGIN CERTIFICATE-----")) {
			return nil, invalid
		}
		block, rest := pem.Decode(left)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, invalid
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return nil, invalid
		}
		ca.Write(pem.EncodeToMemory(block))
		left = bytes.TrimSpace(rest)
	}
	if ca.Len() == 0 {
		return nil, invalid
	}
	return ca.Bytes(), nil
}

type connectorNetwork struct {
	ID         string
	Driver     string
	Internal   bool
	EnableIPv6 bool
	Labels     map[string]string
	Options    map[string]string
	Containers map[string]struct{ IPv4Address string }
}

func (m *Manager) inspectConnectorNetwork(ctx context.Context, config, name string) (connectorNetwork, error) {
	var network connectorNetwork
	out, err := m.command(ctx, config, "network", "inspect", "--format", "{{json .}}", name).CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "not found") || strings.Contains(string(out), "No such network") {
			return network, os.ErrNotExist
		}
		return network, fmt.Errorf("inspect managed MCP connector network: %w", err)
	}
	if json.Unmarshal(out, &network) != nil || network.ID == "" || network.Labels["io.zenloop.managed"] != "mcp-connector" {
		return connectorNetwork{}, fmt.Errorf("MCP connector network lacks the ownership label")
	}
	return network, nil
}

func (m *Manager) connectGateway(ctx context.Context, config, name, gatewayID string) (string, error) {
	if err := m.command(ctx, config, "network", "create", "--driver", "bridge", "--internal", "--ipv6=false",
		"--opt", "com.docker.network.bridge.gateway_mode_ipv4=isolated", "--label", connectorLabel, name).Run(); err != nil {
		return "", fmt.Errorf("create isolated MCP connector network: %w", err)
	}
	if err := m.command(ctx, config, "network", "connect", name, gatewayID).Run(); err != nil {
		return "", fmt.Errorf("attach approved gateway to MCP connector network: %w", err)
	}
	network, err := m.inspectConnectorNetwork(ctx, config, name)
	if err != nil {
		return "", err
	}
	ip, err := netip.ParsePrefix(network.Containers[gatewayID].IPv4Address)
	if err != nil || !ip.Addr().Is4() || len(network.Containers) != 1 ||
		network.Driver != "bridge" || !network.Internal || network.EnableIPv6 ||
		network.Options["com.docker.network.bridge.gateway_mode_ipv4"] != "isolated" {
		return "", fmt.Errorf("isolated MCP network must contain only the approved gateway")
	}
	return ip.Addr().String(), nil
}

func (m *Manager) removeConnectorNetwork(ctx context.Context, config, name string) error {
	network, err := m.inspectConnectorNetwork(ctx, config, name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for id := range network.Containers {
		if err := m.command(ctx, config, "network", "disconnect", "-f", network.ID, id).Run(); err != nil {
			return fmt.Errorf("detach peer from managed MCP connector network: %w", err)
		}
	}
	if err := m.command(ctx, config, "network", "rm", network.ID).Run(); err != nil {
		return fmt.Errorf("remove managed MCP connector network: %w", err)
	}
	return nil
}
