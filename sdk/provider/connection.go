// Package provider defines connection settings and HTTP errors shared by ZenLoop's provider adapters.
package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"

	"github.com/tfukaza/zenloop/sdk/credential"
)

// AuthenticateFunc authenticates a finalized request immediately before sending.
// It must honor cancellation, permit concurrent calls, and preserve URL, method,
// and payload. Login, caching, and refresh remain application-owned.
type AuthenticateFunc func(context.Context, *http.Request) error

// ConnectionConfig selects credentials or explicit authentication.
// Constructors snapshot configuration; callback captures remain shared.
type ConnectionConfig struct {
	Credential   credential.Config
	Authenticate AuthenticateFunc
	Gateway      *GatewayConfig
}

// EnvironmentConnection selects the provider's standard credential variables.
func EnvironmentConnection() ConnectionConfig {
	return ConnectionConfig{Credential: credential.Config{Source: credential.Environment}}
}

// GatewayCredentialAccount is the credential account every gateway key resolves
// under, in place of the provider name used for direct connections.
const GatewayCredentialAccount = "proxy"

// GatewayConfig routes native provider requests to one explicitly authenticated API root.
// None is allowed only for literal loopback addresses. Gateway redirects are forbidden.
type GatewayConfig struct {
	URL          string
	Credential   credential.Config
	Authenticate AuthenticateFunc
}

// Validate checks routing and authentication without retrieving credentials.
func (c ConnectionConfig) Validate() error {
	if c.Gateway == nil {
		if c.Credential.Source == credential.None {
			return errors.New("direct connections require authentication")
		}
		return validateAuth(c.Credential, c.Authenticate)
	}
	if !c.Credential.IsZero() || c.Authenticate != nil {
		return errors.New("gateway and direct authentication are mutually exclusive")
	}
	g := c.Gateway
	if err := validateAuth(g.Credential, g.Authenticate); err != nil {
		return err
	}
	if g.Authenticate == nil && (g.Credential.IsZero() || (g.Credential.Source == credential.Environment && g.Credential.Variable == "")) {
		return errors.New("gateway authentication must be explicit")
	}
	u, err := url.Parse(g.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("gateway URL must be an HTTP(S) API root without user information, query, or fragment")
	}
	ip, err := netip.ParseAddr(u.Hostname())
	loopback := err == nil && ip.IsLoopback()
	if !loopback && (u.Scheme != "https" || g.Credential.Source == credential.None) {
		return errors.New("non-loopback gateways require HTTPS and authentication")
	}
	return nil
}

func validateAuth(c credential.Config, auth AuthenticateFunc) error {
	if auth != nil && !c.IsZero() {
		return errors.New("credential and Authenticate are mutually exclusive")
	}
	return c.Validate()
}

// Clone returns an owned configuration snapshot; callbacks remain shared.
func (c ConnectionConfig) Clone() ConnectionConfig {
	if c.Gateway != nil {
		g := *c.Gateway
		c.Gateway = &g
	}
	return c
}

// ErrResponseTooLarge means a provider response exceeded the 32 MiB body limit.
// Adapters apply this limit to successful, counting, and error responses.
var ErrResponseTooLarge = errors.New("provider response exceeds 32 MiB limit")

// APIError describes an unsuccessful provider HTTP response. Transport and
// cancellation failures retain their original error identities instead.
type APIError struct {
	Provider   string
	StatusCode int
	RequestID  string
	Type       string
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s API: HTTP %d: %s", e.Provider, e.StatusCode, e.Message)
}
