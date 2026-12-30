//go:build zenloop_mcp || zenloop_all

package toolcontainer

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestConnectorRejectsManifestInProject(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(parent, "CaseCheck")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{project: project}
	path := filepath.Join(project, "profiles.yaml")
	writeConnectorFixture(t, path, []byte("profiles: {}\n"))
	link := filepath.Join(t.TempDir(), "profiles.yaml")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	candidates := []string{path, link}
	outside := filepath.Join(t.TempDir(), "profiles.yaml")
	writeConnectorFixture(t, outside, []byte("profiles: {}\n"))
	insideLink := filepath.Join(project, "outside.yaml")
	if err := os.Symlink(outside, insideLink); err != nil {
		t.Fatal(err)
	}
	candidates = append(candidates, insideLink)
	caseAlias := filepath.Join(parent, "casecheck", "profiles.yaml")
	if _, err := os.Stat(caseAlias); err == nil {
		candidates = append(candidates, caseAlias)
	}
	for _, candidate := range candidates {
		err := manager.LoadConnectors(t.Context(), candidate)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "project") {
			t.Fatalf("expected project boundary rejection for %s, got %v", candidate, err)
		}
	}
}

func TestConnectorRejectsTokenInProject(t *testing.T) {
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manager := &Manager{project: project}
	path := filepath.Join(project, "gateway.jwt")
	writeConnectorFixture(t, path, []byte("synthetic"))
	operatorDir := t.TempDir()
	link := filepath.Join(operatorDir, "gateway.jwt")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{path, link} {
		manifest := fmt.Appendf(nil, `profiles:
  fixture:
    image: fixture:local
    command: [/fixture]
    gateway_container: fixture-gateway
    gateway_url: https://gateway.test:8443
    upstream_env: FIXTURE_GATEWAY
    gateway_token_file: %q
`, candidate)
		manifestPath := filepath.Join(operatorDir, "connectors.yaml")
		writeConnectorFixture(t, manifestPath, manifest)
		err := manager.LoadConnectors(t.Context(), manifestPath)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "project") {
			t.Fatalf("expected project boundary rejection for %s, got %v", candidate, err)
		}
	}
}

func TestDockerGatewayConnector(t *testing.T) {
	image := os.Getenv("ZENLOOP_TOOL_CONTAINER_IMAGE")
	if image == "" {
		t.Skip("set ZENLOOP_TOOL_CONTAINER_IMAGE to run Docker qualification")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	project := t.TempDir()
	if err := os.Chmod(project, 0755); err != nil {
		t.Fatal(err)
	}
	writeConnectorFixture(t, filepath.Join(project, "project-marker"), []byte("must not be mounted into connector"))
	operatorDir := t.TempDir()
	manager, err := New(ctx, project, image)
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.OpenRooted(manager.ProjectDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	filesForTools := files.Scoped(workspace.Scope{Revision: 1})
	dockerConfig := t.TempDir()
	docker := func(args ...string) string {
		t.Helper()
		out, err := manager.command(ctx, dockerConfig, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %s: %v", args[0], out, err)
		}
		return strings.TrimSpace(string(out))
	}

	// The gateway canary also listens on the default bridge, where the connector
	// must be unable to reach it. Its isolated-network listener is the positive control.
	cert, key := makeConnectorCertificate(t, "gateway.test")
	secretDir := filepath.Join(operatorDir, "gateway")
	if err := os.Mkdir(secretDir, 0755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"certificate.pem": cert, "key.pem": key} {
		if err := os.WriteFile(filepath.Join(secretDir, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	gateway := "zlc-connector-test-" + strings.ToLower(rand.Text())
	firstJWT := fixtureJWT(t, "first")
	nextJWT := fixtureJWT(t, "rotated")
	docker("run", "--detach", "--rm", "--name", gateway, "--pull=never",
		"--mount", "type=bind,src="+secretDir+",dst=/gateway,readonly",
		"--entrypoint", "python3", manager.ImageID(), "-c", connectorGatewayFixture, firstJWT, nextJWT)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = manager.command(cleanup, dockerConfig, "rm", "-f", gateway).Run()
	})
	docker("exec", gateway, "python3", "-c", connectorGatewayReady)
	canary := docker("inspect", "--format", "{{(index .NetworkSettings.Networks \"bridge\").IPAddress}}", gateway)
	if canary == "" {
		t.Fatal("gateway canary has no bridge address")
	}

	tokenPath := filepath.Join(operatorDir, "workload.jwt")
	caPath := filepath.Join(operatorDir, "gateway.pem")
	manifestPath := filepath.Join(operatorDir, "connectors.yaml")
	writeConnectorFixture(t, tokenPath, []byte(firstJWT))
	writeConnectorFixture(t, caPath, cert)
	profile := map[string]any{
		"image": image, "command": []string{"/usr/bin/python3", "-c", connectorMCPFixture, canary},
		"gateway_container": gateway, "gateway_url": "https://gateway.test:8443",
		"gateway_token_file": tokenPath, "upstream_env": "FIXTURE_GATEWAY", "ca_file": caPath,
	}
	broken := make(map[string]any, len(profile))
	for k, v := range profile {
		broken[k] = v
	}
	broken["command"] = []string{"/nonexistent-connector"}
	manifest, err := json.Marshal(map[string]any{"profiles": map[string]any{"approved": profile, "second": profile, "broken": broken}})
	if err != nil {
		t.Fatal(err)
	}
	writeConnectorFixture(t, manifestPath, manifest)
	if err := manager.LoadConnectors(ctx, manifestPath); err != nil {
		t.Fatal(err)
	}
	t.Run("project cannot change an approved profile", func(t *testing.T) {
		for name, server := range map[string]code.MCPServerConfig{
			"unapproved": {Connector: "missing"},
			"command":    {Connector: "approved", Command: "echo"},
			"arguments":  {Connector: "approved", Args: []string{"--token"}},
			"env":        {Connector: "approved", Env: map[string]string{"TOKEN": "override"}},
			"cwd":        {Connector: "approved", Cwd: "."},
			"url":        {Connector: "approved", URL: "https://example.invalid"},
			"headers":    {Connector: "approved", Headers: map[string]string{"Authorization": "override"}},
		} {
			t.Run(name, func(t *testing.T) {
				cfg := code.MCPConfig{Servers: map[string]code.MCPServerConfig{"test": server}}
				if err := manager.ValidateMCP(cfg); err == nil {
					t.Fatal("accepted unapproved project connector configuration")
				}
			})
		}
	})
	config := func(profile string) code.MCPConfig {
		return code.MCPConfig{Servers: map[string]code.MCPServerConfig{"fixture": {Connector: profile}}}
	}

	gatewayNetworks := func() map[string]struct {
		IPAddress string
		NetworkID string
	} {
		t.Helper()
		var networks map[string]struct {
			IPAddress string
			NetworkID string
		}
		if err := json.Unmarshal([]byte(docker("inspect", "--format", "{{json .NetworkSettings.Networks}}", gateway)), &networks); err != nil {
			t.Fatal(err)
		}
		return networks
	}
	assertGatewayDetached := func() {
		t.Helper()
		networks := gatewayNetworks()
		if len(networks) != 1 || networks["bridge"].IPAddress != canary {
			t.Fatalf("left gateway attached to connector network: %+v", networks)
		}
	}
	if scope, err := manager.Start(ctx, config("broken")); err == nil {
		_ = scope.Close()
		t.Fatal("started a connector with no executable")
	}
	assertGatewayDetached()

	run := func(want string) {
		t.Helper()
		scope, err := manager.Start(ctx, config("approved"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = scope.Close() })
		var gatewayIP, networkID string
		for name, network := range gatewayNetworks() {
			if name != "bridge" {
				if gatewayIP != "" {
					t.Fatal("gateway attached to multiple connector networks")
				}
				gatewayIP, networkID = network.IPAddress, network.NetworkID
			}
		}
		if gatewayIP == "" || networkID == "" {
			t.Fatal("gateway did not join the dedicated connector network")
		}
		bindings, err := scope.Bind(code.Bindings{})
		if err != nil {
			t.Fatal(err)
		}
		var called bool
		server, ok := bindings.MCP.Server("fixture")
		if !ok {
			t.Fatal("fixture server is missing")
		}
		for _, member := range server.Tools {
			connectorTool := member.Tool
			if !strings.HasPrefix(connectorTool.Definition().Name, "mcp__fixture__probe_") {
				continue
			}
			called = true
			result, err := connectorTool.Execute(tool.Context{Context: ctx}, json.RawMessage("{}"))
			if err != nil || !strings.Contains(string(result.Data), want+":blocked:denied:unmounted:no-route") {
				t.Fatalf("connector result: %s, %v", result.Data, err)
			}
		}
		if !called {
			t.Fatal("connector did not publish its probe tool")
		}
		bash, err := code.BuildTool("bash", bindings)
		if err != nil {
			t.Fatal(err)
		}
		command := fmt.Sprintf("test -z \"${ZENLOOP_MCP_GATEWAY_TOKEN:-}\" && python3 -c 'import socket,sys; s=socket.socket(); s.settimeout(1); sys.exit(0 if s.connect_ex((%q, 8443)) != 0 else 1)'", gatewayIP)
		raw, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		result, err := bash.Execute(tool.Context{Context: ctx}, raw)
		if err != nil || !strings.Contains(string(result.Data), `"exit_code":0`) {
			t.Fatalf("offline Bash reached the live gateway or received its credential: %s, %v", result.Data, err)
		}
		python, err := code.BuildTool("execute_code", bindings)
		if err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf("import os, socket\nassert not os.getenv('ZENLOOP_MCP_GATEWAY_TOKEN')\ns = socket.socket()\ns.settimeout(1)\nassert s.connect_ex((%q, 8443)) != 0", gatewayIP)
		raw, err = json.Marshal(map[string]string{"code": body})
		if err != nil {
			t.Fatal(err)
		}
		result, err = python.Execute(tool.Context{Context: ctx, Files: filesForTools}, raw)
		if err != nil || !strings.Contains(string(result.Data), `"exit_code":0`) {
			t.Fatalf("offline Python reached the live gateway or received its credential: %s, %v", result.Data, err)
		}
		if err := scope.Close(); err != nil {
			t.Fatal(err)
		}
		assertGatewayDetached()
		out, err := manager.command(ctx, dockerConfig, "network", "inspect", networkID).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "not found") {
			t.Fatalf("connector network survived close: %s, %v", out, err)
		}
	}

	run("first")
	writeConnectorFixture(t, tokenPath, []byte(nextJWT))
	run("rotated")

	t.Run("mixed MCP catalogs", func(t *testing.T) {
		localScript := filepath.Join(project, "local.py")
		if err := os.WriteFile(localScript, []byte(connectorMCPFixture), 0644); err != nil {
			t.Fatal(err)
		}
		scope, err := manager.Start(ctx, code.MCPConfig{Servers: map[string]code.MCPServerConfig{
			"managed": {Connector: "approved"},
			"second":  {Connector: "second"},
			"local":   {Command: "python3", Args: []string{"local.py"}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = scope.Close() })
		bindings, err := scope.Bind(code.Bindings{})
		if err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{"managed": "gateway-resource", "second": "gateway-resource", "local": "local-resource"} {
			server, ok := bindings.MCP.Server(name)
			if !ok {
				t.Fatalf("missing MCP server %q", name)
			}
			registry, err := tool.NewRegistry(server.Helpers)
			if err != nil {
				t.Fatal(err)
			}
			listResources, ok := registry.Lookup("list_mcp_resources")
			if !ok {
				t.Fatalf("MCP resource helper is missing for %q", name)
			}
			result, err := listResources.Execute(tool.Context{Context: ctx}, fmt.Appendf(nil, `{"server":%q}`, name))
			if err != nil || !strings.Contains(string(result.Data), want) {
				t.Fatalf("MCP resource list for %s: %s, %v", name, result.Data, err)
			}
		}
		if err := scope.Close(); err != nil {
			t.Fatal(err)
		}
		assertGatewayDetached()
	})
}

func writeConnectorFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func makeConnectorCertificate(t *testing.T, host string) ([]byte, []byte) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	spec := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{host}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, spec, spec, public, private)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
}

func fixtureJWT(t *testing.T, subject string) string {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"EdDSA","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"sub":%q,"aud":"fixture","exp":%d}`, subject, time.Now().Add(time.Hour).Unix()))
	message := header + "." + payload
	return message + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(message)))
}

const connectorGatewayFixture = `
import http.server, ssl, sys
class Gateway(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        expected = dict(zip(sys.argv[1:], ["first", "rotated"]))
        token = self.headers.get("Authorization", "").removeprefix("Bearer ")
        if self.path != "/fixture" or token not in expected:
            self.send_error(403)
            return
        self.send_response(200)
        self.end_headers()
        self.wfile.write(expected[token].encode())
server = http.server.HTTPServer(("0.0.0.0", 8443), Gateway)
tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
tls.load_cert_chain("/gateway/certificate.pem", "/gateway/key.pem")
server.socket = tls.wrap_socket(server.socket, server_side=True)
server.serve_forever()
`

const connectorGatewayReady = `
import socket, time
for _ in range(50):
    try:
        with socket.create_connection(("127.0.0.1", 8443), timeout=0.1):
            break
    except OSError:
        time.sleep(0.1)
else:
    raise RuntimeError("the synthetic gateway never opened its listener")
`

const connectorMCPFixture = `
import json, os, socket, ssl, sys, urllib.error, urllib.request

def probe():
    base = os.environ["FIXTURE_GATEWAY"]
    headers = {"Authorization": "Bearer " + os.environ["ZENLOOP_MCP_GATEWAY_TOKEN"]}
    tls = ssl.create_default_context()
    def fetch(path):
        req = urllib.request.Request(base + path, headers=headers)
        with urllib.request.urlopen(req, context=tls, timeout=2) as response:
            return response.read().decode()
    outcome = fetch("/fixture")
    try:
        with socket.create_connection((sys.argv[1], 8443), timeout=1):
            outcome += ":reached"
    except OSError:
        outcome += ":blocked"
    try:
        fetch("/another-profile")
        outcome += ":authorized"
    except urllib.error.HTTPError as error:
        outcome += ":denied" if error.code == 403 else ":unexpected-error"
    outcome += ":mounted" if os.path.exists("/workspace/project-marker") else ":unmounted"
    with open("/proc/net/route") as routes:
        outcome += ":default-route" if any(row.split()[1] == "00000000" for row in list(routes)[1:]) else ":no-route"
    return outcome

for line in sys.stdin:
    req = json.loads(line)
    if "id" not in req:
        continue
    method = req["method"]
    if method == "initialize":
        result = {"protocolVersion": req["params"]["protocolVersion"], "capabilities": {"tools": {}, "resources": {}}, "serverInfo": {"name": "fixture", "version": "1"}}
    elif method == "tools/list":
        result = {"tools": [{"name": "probe", "description": "Probe the gateway and network boundary", "inputSchema": {"type": "object"}}]}
    elif method == "resources/list":
        name = "gateway-resource" if "FIXTURE_GATEWAY" in os.environ else "local-resource"
        result = {"resources": [{"uri": "file:///" + name, "name": name}]}
    elif method == "tools/call":
        try:
            result = {"content": [{"type": "text", "text": probe()}]}
        except Exception as error:
            result = {"isError": True, "content": [{"type": "text", "text": repr(error)}]}
    else:
        print(json.dumps({"jsonrpc": "2.0", "id": req["id"], "error": {"code": -32601, "message": "Method not found"}}), flush=True)
        continue
    print(json.dumps({"jsonrpc": "2.0", "id": req["id"], "result": result}), flush=True)
`
