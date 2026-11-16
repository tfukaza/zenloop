package garden

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

type peerIdentityKey struct{}

func requestIdentity(ctx context.Context) string {
	identity, _ := ctx.Value(peerIdentityKey{}).(string)
	return identity
}

func (c *Config) resolveTransport() error {
	invalid := func() error {
		return fmt.Errorf("%w: select an absolute Unix socket or TLS listener with certificates, client CA and URI identity allowlist", messaging.ErrInvalidArgument)
	}
	if c.ListenAddress == "" {
		if !filepath.IsAbs(c.SocketPath) || c.TLSConfig != nil || len(c.AllowedClientIdentities) != 0 {
			return invalid()
		}
		return nil
	}
	if c.SocketPath != "" || c.TLSConfig == nil || len(c.TLSConfig.Certificates) == 0 || c.TLSConfig.ClientCAs == nil || len(c.AllowedClientIdentities) == 0 {
		return invalid()
	}
	if _, _, err := net.SplitHostPort(c.ListenAddress); err != nil {
		return invalid()
	}
	for _, id := range c.AllowedClientIdentities {
		uri, err := url.Parse(id)
		if err != nil || uri.Scheme == "" || uri.String() != id || uri.Fragment != "" {
			return invalid()
		}
	}
	// Only static certificate material is accepted; callbacks cannot replace verification.
	input := c.TLSConfig
	if input.GetConfigForClient != nil || input.GetCertificate != nil || input.VerifyConnection != nil || input.VerifyPeerCertificate != nil || input.InsecureSkipVerify {
		return invalid()
	}
	certificates := make([]tls.Certificate, len(input.Certificates))
	for i, certificate := range input.Certificates {
		if len(certificate.Certificate) == 0 || certificate.PrivateKey == nil {
			return invalid()
		}
		if _, err := x509.ParseCertificate(certificate.Certificate[0]); err != nil {
			return invalid()
		}
		certificates[i] = certificate
		certificates[i].SupportedSignatureAlgorithms = slices.Clone(certificate.SupportedSignatureAlgorithms)
		certificates[i].Certificate = make([][]byte, len(certificate.Certificate))
		for j, der := range certificate.Certificate {
			certificates[i].Certificate[j] = slices.Clone(der)
		}
		certificates[i].Leaf = nil
		certificates[i].OCSPStaple = slices.Clone(certificate.OCSPStaple)
		certificates[i].SignedCertificateTimestamps = make([][]byte, len(certificate.SignedCertificateTimestamps))
		for j, timestamp := range certificate.SignedCertificateTimestamps {
			certificates[i].SignedCertificateTimestamps[j] = slices.Clone(timestamp)
		}
	}
	c.AllowedClientIdentities = slices.Clone(c.AllowedClientIdentities)
	c.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: certificates, ClientCAs: input.ClientCAs.Clone(), ClientAuth: tls.RequireAndVerifyClientCert, NextProtos: []string{"http/1.1"}}
	c.TLSConfig.VerifyConnection = func(state tls.ConnectionState) error {
		_, err := verifiedIdentity(state, c.AllowedClientIdentities)
		return err
	}
	return nil
}

func (c Config) listen() (net.Listener, error) {
	if c.ListenAddress != "" {
		return tls.Listen("tcp", c.ListenAddress, c.TLSConfig)
	}
	if err := prepareSocket(c.SocketPath); err != nil {
		return nil, err
	}
	listener, err := net.Listen("unix", c.SocketPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(c.SocketPath, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func verifiedIdentity(state tls.ConnectionState, allowed []string) (string, error) {
	if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 {
		return "", errors.New("verified client certificate required")
	}
	uris := state.PeerCertificates[0].URIs
	if len(uris) != 1 || !slices.Contains(allowed, uris[0].String()) {
		return "", errors.New("client identity is not allowed")
	}
	return uris[0].String(), nil
}

func (s *Server) peerIdentity(r *http.Request) (string, error) {
	if s.cfg.ListenAddress == "" {
		return "", nil
	}
	if r.TLS == nil {
		return "", messaging.ErrDenied
	}
	return verifiedIdentity(*r.TLS, s.cfg.AllowedClientIdentities)
}

// hostOperation runs under the store lock, including lifecycle continuations.
func (s *Server) hostOperation(r wire.Request) bool {
	if r.Kind == "host_queues" || r.Kind == "begin_host_delete" {
		return true
	}
	if r.Kind == "finish_channel" || r.Kind == "cancel_channel" {
		p := s.store.pending[r.Token]
		return p != nil && p.Kind == "begin_host_delete"
	}
	return false
}
