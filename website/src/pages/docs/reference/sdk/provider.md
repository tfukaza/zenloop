---
layout: ../../../../layouts/Docs.astro
title: "sdk/provider API"
---

# sdk/provider API


Import `github.com/tfukaza/zenloop/sdk/provider`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/provider)

```go
package provider // import "github.com/tfukaza/zenloop/sdk/provider"

Package provider defines errors shared by Zenloop's HTTP provider adapters.

VARIABLES

var ErrResponseTooLarge = errors.New("provider response exceeds 32 MiB limit")
    ErrResponseTooLarge means a provider response exceeded the 32 MiB body
    limit. Adapters apply this limit to successful, counting, and error
    responses.


TYPES

type APIError struct {
	Provider   string
	StatusCode int
	RequestID  string
	Type       string
	Code       string
	Message    string
}
    APIError describes an unsuccessful provider HTTP response. Transport and
    cancellation failures retain their original error identities instead.

func (e *APIError) Error() string

type AuthenticateFunc func(context.Context, *http.Request) error
    AuthenticateFunc authenticates a finalized request immediately
    before sending. It must honor cancellation, permit concurrent calls,
    and preserve URL, method, and payload. Login, caching, and refresh remain
    application-owned.

type ConnectionConfig struct {
	Credential   credential.Config
	Authenticate AuthenticateFunc
	Gateway      *GatewayConfig
}
    ConnectionConfig selects environment credentials by default, or explicit
    authentication. Constructors snapshot configuration; callback captures
    remain shared.

func (c ConnectionConfig) Clone() ConnectionConfig
    Clone returns an owned configuration snapshot; callbacks remain shared.

func (c ConnectionConfig) Validate() error
    Validate checks routing and authentication without retrieving credentials.

type GatewayConfig struct {
	URL          string
	Credential   credential.Config
	Authenticate AuthenticateFunc
}
    GatewayConfig routes native provider requests to one explicitly
    authenticated API root. None is allowed only for literal loopback addresses.
    Gateway redirects are forbidden.
```
