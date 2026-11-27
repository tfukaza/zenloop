// Package identity loads the Compose example's separately provisioned TLS identities.
package identity

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"
)

// Client loads the application's identity and verifies the Compose worker name.
func Client(dir string) (*tls.Config, error) {
	config, roots, err := load(dir, "app")
	if err != nil {
		return nil, err
	}
	config.RootCAs, config.ServerName = roots, "tool-worker"
	return config, nil
}

// Server loads the worker identity and requires certificates from the example CA.
func Server(dir string) (*tls.Config, error) {
	config, roots, err := load(dir, "worker")
	if err != nil {
		return nil, err
	}
	config.ClientCAs, config.ClientAuth = roots, tls.RequireAndVerifyClientCert
	return config, nil
}

func load(dir, name string) (*tls.Config, *x509.CertPool, error) {
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, name+"-cert.pem"), filepath.Join(dir, name+"-key.pem"))
	if err != nil {
		return nil, nil, fmt.Errorf("load %s identity: %w", name, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
	if err != nil {
		return nil, nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(raw) {
		return nil, nil, fmt.Errorf("invalid CA certificate")
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}, roots, nil
}
