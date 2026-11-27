---
layout: ../../../../layouts/Docs.astro
title: "code/server API"
---

# code/server API


Import `github.com/tfukaza/zenloop/code/server`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/code/server)

```go
package server // import "github.com/tfukaza/zenloop/code/server"

Package server hosts persistent coding sessions independently of HTTP clients.

TYPES

type Config struct {
	// MaxRequestBytes bounds encoded HTTP bodies; zero selects 4 MiB.
	MaxRequestBytes   int64
	WorkingDir, Token string
	NewSession        func(context.Context) (*sdk.Session, error)
}

type Server struct {
	// Has unexported fields.
}
    Server owns sessions, receipt waiters, and notification subscriptions.

func New(ctx context.Context, cfg Config) (*Server, error)

func (s *Server) Close(ctx context.Context) error

func (s *Server) Handler() http.Handler
```
