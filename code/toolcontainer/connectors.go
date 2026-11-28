package toolcontainer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/mcp"
	"go.yaml.in/yaml/v3"
)

const gatewayTokenEnv = "ZENLOOP_MCP_GATEWAY_TOKEN"
const connectorLabel = "io.zenloop.managed=mcp-connector"

var connectorEnvName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
var connectorHostname = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]*$`)

type connectorProfile struct {
	Image            string   `yaml:"image"`
	Command          []string `yaml:"command"`
	GatewayContainer string   `yaml:"gateway_container"`
	GatewayURL       string   `yaml:"gateway_url"`
	GatewayTokenFile string   `yaml:"gateway_token_file"`
	UpstreamEnv      string   `yaml:"upstream_env"`
	CAFile           string   `yaml:"ca_file"`
}

// LoadConnectors snapshots operator-approved profiles before the manager opens sessions.
// Gateway tokens are loaded independently when an owning scope starts.
func (m *Manager) LoadConnectors(ctx context.Context, path string) error {
	if path == "" {
		return nil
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
		catalogs = append(catalogs, mcpCatalog{tools: client.Tools(), desc: client.Descriptions()})
	}
	return catalogs, closeScope, nil
}

func (m *Manager) startConnector(ctx context.Context, config, server string, profile connectorProfile, description string) (*mcp.Client, func() error, error) {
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
	var client *mcp.Client
	closeConnector := func() error {
		defer lease.Close()
		var closeErr error
		if client != nil {
			closeErr = client.Close()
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
	client, err = mcp.Connect(ctx, map[string]mcp.ServerConfig{
		server: {Command: m.dockerPath, Args: args, Env: map[string]string{gatewayTokenEnv: token}, Description: description},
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
