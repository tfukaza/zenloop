---
layout: ../../../../../layouts/Docs.astro
title: "sdk/messaging/embedded API"
---

# sdk/messaging/embedded API


Import `github.com/tfukaza/zenloop/sdk/messaging/embedded`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/messaging/embedded)

```go
package embedded // import "github.com/tfukaza/zenloop/sdk/messaging/embedded"

Package embedded implements bounded, event-driven, in-process messaging.
It imports no network client and enables no SDK session behavior implicitly.

FUNCTIONS

func New(backendCtx context.Context, cfg messaging.Config) (messaging.Broker, error)
    New constructs an explicitly enabled broker. Configuration is copied;
    callback captures remain shared. No goroutine runs while idle. Backend
    cancellation starts cleanup and permanently ends admission; Close joins that
    cleanup.
```
