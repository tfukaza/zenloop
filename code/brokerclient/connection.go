package brokerclient

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

func resolveConnection(cfg Config) (Config, error) {
	invalid := func() (Config, error) {
		return Config{}, fmt.Errorf("%w: select an absolute Unix socket or HTTPS origin with a verified client TLS configuration", messaging.ErrInvalidArgument)
	}
	if cfg.SocketPath != "" {
		if !filepath.IsAbs(cfg.SocketPath) || cfg.Endpoint != "" || cfg.TLSConfig != nil {
			return invalid()
		}
		return cfg, nil
	}
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Path != "" || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || endpoint.Opaque != "" || endpoint.String() != cfg.Endpoint {
		return invalid()
	}
	config := cfg.TLSConfig
	if config == nil || config.InsecureSkipVerify || len(config.Certificates) == 0 || config.GetClientCertificate != nil || config.VerifyConnection != nil || config.VerifyPeerCertificate != nil || config.ServerName != "" && config.ServerName != endpoint.Hostname() || config.MaxVersion != 0 && config.MaxVersion < tls.VersionTLS13 {
		return invalid()
	}
	snapshot := config.Clone()
	snapshot.NextProtos = slices.Clone(config.NextProtos)
	snapshot.CipherSuites = slices.Clone(config.CipherSuites)
	snapshot.CurvePreferences = slices.Clone(config.CurvePreferences)
	snapshot.EncryptedClientHelloConfigList = slices.Clone(config.EncryptedClientHelloConfigList)
	snapshot.MinVersion = max(config.MinVersion, tls.VersionTLS13)
	if config.RootCAs != nil {
		snapshot.RootCAs = config.RootCAs.Clone()
	}
	if config.ClientCAs != nil {
		snapshot.ClientCAs = config.ClientCAs.Clone()
	}
	snapshot.Certificates = make([]tls.Certificate, len(config.Certificates))
	for i, certificate := range config.Certificates {
		if len(certificate.Certificate) == 0 || certificate.PrivateKey == nil {
			return invalid()
		}
		copy := certificate
		copy.Certificate = make([][]byte, len(certificate.Certificate))
		for j, der := range certificate.Certificate {
			copy.Certificate[j] = slices.Clone(der)
		}
		copy.OCSPStaple = slices.Clone(certificate.OCSPStaple)
		copy.SignedCertificateTimestamps = make([][]byte, len(certificate.SignedCertificateTimestamps))
		for j, sct := range certificate.SignedCertificateTimestamps {
			copy.SignedCertificateTimestamps[j] = slices.Clone(sct)
		}
		copy.SupportedSignatureAlgorithms = slices.Clone(certificate.SupportedSignatureAlgorithms)
		copy.Leaf, err = x509.ParseCertificate(copy.Certificate[0])
		if err != nil {
			return invalid()
		}
		snapshot.Certificates[i] = copy
	}
	cfg.TLSConfig = snapshot
	return cfg, nil
}

func (c *Client) origin() string {
	if c.cfg.Endpoint != "" {
		return c.cfg.Endpoint
	}
	return "http://broker"
}
