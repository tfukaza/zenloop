package protocol

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/tool"
	"io"
	"math/big"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const WorkerName = "zenloop-tool-worker"
const HostIdentity = "spiffe://zenloop.local/tool-host"
const BootstrapLimit = 4 << 20

type Identity struct {
	Certificate []byte
	Key         []byte
}

func NewIdentity(host bool) (Identity, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return Identity{}, err
	}
	subject := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute),
		NotAfter: time.Now().Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{WorkerName},
	}
	if host {
		uri, _ := url.Parse(HostIdentity)
		subject.DNSNames = nil
		subject.URIs = []*url.URL{uri}
		subject.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	cert, err := x509.CreateCertificate(rand.Reader, subject, subject, public, private)
	return Identity{Certificate: cert, Key: []byte(private)}, err
}

func TLSConfig(local Identity, peer []byte) (*tls.Config, error) {
	if len(local.Key) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("invalid tool-worker identity")
	}
	cert, err := x509.ParseCertificate(peer)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{local.Certificate}, PrivateKey: ed25519.PrivateKey(local.Key)}},
		RootCAs:      pool, ClientCAs: pool, ServerName: WorkerName, MinVersion: tls.VersionTLS13,
	}, nil
}

func ReadBootstrap(reader *bufio.Reader, value any) error {
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	return decoder.Decode(value)
}

func WriteBootstrap(out io.Writer, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(raw) >= BootstrapLimit {
		return fmt.Errorf("tool-worker catalog exceeds Bootstrap limit")
	}
	_, err = out.Write(append(raw, '\n'))
	return err
}

// StreamConn supplies deadline-aware streams without exposing any host socket.
func StreamConn(input io.Reader, output io.WriteCloser) (net.Conn, <-chan struct{}) {
	conn, bridge := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(bridge, input)
		_ = bridge.Close()
	}()
	go func() {
		_, _ = io.Copy(output, bridge)
		_ = output.Close()
		_ = bridge.Close()
	}()
	return conn, done
}

type singleListener struct {
	conn   net.Conn
	served bool
	done   <-chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (l *singleListener) Accept() (net.Conn, error) {
	if !l.served {
		l.served = true
		return l.conn, nil
	}
	select {
	case <-l.done:
	case <-l.closed:
	}
	return nil, net.ErrClosed
}

func (l *singleListener) Close() error   { l.once.Do(func() { close(l.closed) }); return l.conn.Close() }
func (l *singleListener) Addr() net.Addr { return l.conn.LocalAddr() }

const Workspace = "/workspace"

type Bootstrap struct {
	Worker Identity
	Host   []byte
	MCP    code.MCPConfig
}

type Catalog struct {
	ScopedFiles  bool
	StartupError string `json:"error,omitempty"`
	Tools        []Tool
	MCP          map[string]string
	Sources      map[string]string
	Skills       []Skill
	MCPTools     []string
}

type Skill struct {
	Name, Description, Instructions string
	Scripts                         []Script
}

type Script struct {
	Name, Remote string
	Execution    tool.ExecutionOptions
}

type Tool struct {
	Definition tool.Definition
	Foreground bool
}

var FilesystemTools = []string{"read", "write", "edit", "search", "glob", "view_image", "bash", "execute_code"}
var ScopedTools = []string{"read", "write", "edit", "search", "glob", "view_image", "execute_code"}
var ScriptTools = []string{"read", "write", "edit", "search", "glob"}

func Reserved(name string) bool {
	return slices.Contains(code.ToolNames(), name) || strings.HasPrefix(name, "zlc_skill_") ||
		slices.Contains([]string{"search_tools", "load_tools", "reload", "reload_docs", "reload_skills", "reload_config", "run_definition", "run_status", "run_skill_script", "load_skill", "list_project_agents", "send_message", "spawn_agent"}, name)
}

type NamedTool struct {
	tool.Tool
	Name       string
	ToolSource string
}

func (t NamedTool) Definition() tool.Definition {
	def := t.Tool.Definition()
	def.Name = t.Name
	return def
}
func (t NamedTool) Source() string           { return t.ToolSource }
func (t NamedTool) RequiresForeground() bool { return RequiresForeground(t.Tool) }
func RequiresForeground(t tool.Tool) bool {
	v, ok := t.(interface{ RequiresForeground() bool })
	return ok && v.RequiresForeground()
}

func Listener(conn net.Conn, done <-chan struct{}) net.Listener {
	return &singleListener{conn: conn, done: done, closed: make(chan struct{})}
}
