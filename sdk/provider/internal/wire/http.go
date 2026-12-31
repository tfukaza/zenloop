// Package wire carries JSON requests and responses between provider adapters
// and their HTTP endpoints.
package wire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/tfukaza/zenloop/sdk/httpbody"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
)

// HTTP sends complete JSON requests through a reusable caller-owned client.
// All fields are frozen at construction; requests have no conversation state.
type HTTP struct {
	BaseURL    string
	Connection provider.ConnectionConfig
	Provider   string
	Client     *http.Client
	Headers    http.Header
	// DirectKeyHeader carries the resolved API key on direct connections. Empty
	// selects Authorization: Bearer, which gateway connections always use.
	DirectKeyHeader string
	// ErrorMessage reads the message of an error body that has no error.message.
	// Nil leaves such bodies to the HTTP status text.
	ErrorMessage func(body []byte) string
}

const maxResponseBytes = 32 << 20

// Post merges frozen options into a request-owned object, shares prepared payloads, and
// accepts response bodies up to 32 MiB. It performs no retries or continuation.
func (h *HTTP) Post(ctx context.Context, path string, fields map[string]any, options map[string]json.RawMessage) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	body, err := Encode(fields, options)
	if err != nil {
		return nil, fmt.Errorf("%s: encode request: %w", h.Provider, err)
	}
	endpoint := h.Endpoint(path)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body.Reader())
	if err != nil {
		return nil, fmt.Errorf("%s: create request: %w", h.Provider, err)
	}
	req.ContentLength = body.Len()
	req.GetBody = func() (io.ReadCloser, error) { return body.Reader(), nil }
	req.Header.Set("Content-Type", "application/json")
	return h.do(ctx, req)
}

// Get fetches JSON with the same authentication and response limits as Post.
func (h *HTTP) Get(ctx context.Context, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.Endpoint(path), nil)
	if err != nil {
		return nil, fmt.Errorf("%s: create request: %w", h.Provider, err)
	}
	return h.do(ctx, req)
}

// ModelLookupError marks a catalog lookup's 404 while preserving the API error.
func ModelLookupError(err error) error {
	var apiErr *provider.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return errors.Join(model.ErrModelNotFound, err)
	}
	return err
}

// Endpoint returns the effective URL for a provider API path.
func (h *HTTP) Endpoint(path string) string {
	return strings.TrimRight(h.BaseURL, "/") + "/" + strings.TrimLeft(path, "/")
}

func (h *HTTP) do(ctx context.Context, req *http.Request) ([]byte, error) {
	req.Header.Set("Accept", "application/json")
	for key, values := range h.Headers {
		req.Header[key] = append([]string(nil), values...)
	}
	auth := h.Connection.Authenticate
	if h.Connection.Gateway != nil {
		auth = h.Connection.Gateway.Authenticate
	}
	if auth != nil {
		originalURL, method := req.URL.String(), req.Method
		if err := auth(ctx, req); err != nil {
			return nil, credentialFailure{provider: h.Provider, cause: err}
		}
		if req.URL == nil || req.URL.String() != originalURL || req.Method != method {
			return nil, fmt.Errorf("%s: authentication must preserve destination and method", h.Provider)
		}
	} else {
		key, err := h.resolveCredential(ctx)
		if err != nil {
			return nil, credentialFailure{provider: h.Provider, cause: err}
		}
		if h.Connection.Gateway == nil && h.DirectKeyHeader != "" {
			req.Header.Set(h.DirectKeyHeader, key)
		} else if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	client := sameOriginClient(h.Client)
	if h.Connection.Gateway != nil {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("proxy redirects are not allowed") }
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.Provider, err)
	}
	defer resp.Body.Close()
	data, err := httpbody.Read(resp.Body, maxResponseBytes, resp.ContentLength)
	if err != nil {
		return nil, fmt.Errorf("%s: read response: %w", h.Provider, err)
	}
	if len(data) > maxResponseBytes {
		return nil, fmt.Errorf("%s: %w", h.Provider, provider.ErrResponseTooLarge)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, h.apiError(resp, data)
	}
	return data, nil
}

// sameOriginClient keeps credentials and conversation bodies on the configured
// origin while preserving the caller's transport, timeout, and redirect policy.
func sameOriginClient(client *http.Client) http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	copy := *client
	checkRedirect := client.CheckRedirect
	copy.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		origin := via[0].URL
		if req.URL.Scheme != origin.Scheme || !strings.EqualFold(req.URL.Host, origin.Host) {
			return errors.New("redirect outside the provider origin is not allowed")
		}
		if checkRedirect != nil {
			return checkRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return copy
}

func (h *HTTP) apiError(resp *http.Response, body []byte) error {
	fields := DecodeObject(DecodeObject(body)["error"])
	e := &provider.APIError{Provider: h.Provider, StatusCode: resp.StatusCode,
		Message: String(fields["message"]), Type: String(fields["type"]), Code: String(fields["code"])}
	if e.Type == "" {
		e.Type = String(fields["status"])
	}
	if e.Code == "" {
		if code := Counter(fields["code"]); code != nil {
			e.Code = fmt.Sprint(*code)
		}
	}
	if e.Message == "" && h.ErrorMessage != nil {
		e.Message = h.ErrorMessage(body)
	}
	if e.Message == "" {
		e.Message = http.StatusText(resp.StatusCode)
	}
	for _, header := range []string{"x-request-id", "request-id", "x-goog-request-id"} {
		if e.RequestID = resp.Header.Get(header); e.RequestID != "" {
			break
		}
	}
	return e
}

// credentialFailure keeps arbitrary source error text out of logs while retaining identity.
type credentialFailure struct {
	provider string
	cause    error
}

func (e credentialFailure) Error() string {
	return e.provider + ": authentication failed; check the configured credential source"
}
func (e credentialFailure) Unwrap() error { return e.cause }

func (h *HTTP) resolveCredential(ctx context.Context) (string, error) {
	if h.Connection.Gateway == nil {
		return h.Connection.Credential.Resolve(ctx, h.Provider)
	}
	return h.Connection.Gateway.Credential.Resolve(ctx, provider.GatewayCredentialAccount)
}
