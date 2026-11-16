---
layout: ../../../../layouts/Docs.astro
title: "sdk/credential API"
---

# sdk/credential API


Import `github.com/tfukaza/zenloop/sdk/credential`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/credential)

```go
package credential // import "github.com/tfukaza/zenloop/sdk/credential"

Package credential reads API keys from host-owned external sources.

CONSTANTS

const MaxBytes = 64 << 10
    MaxBytes bounds credential values, before trimming.


FUNCTIONS

func AuthorizeKeychain(ctx context.Context, provider string) error
    AuthorizeKeychain verifies read access to an existing provider entry.
    On macOS it permits an approval dialog, then verifies access again without
    prompting. Linux only checks existing access. It never unlocks the store,
    replaces a key, returns secret bytes, or changes permissions without
    the user's OS approval. Use a caller deadline appropriate for user
    interaction; a displayed synchronous macOS dialog cannot be interrupted
    by context cancellation. Embedders must coordinate with other users of
    Security.framework's process-wide UI policy.

func DeleteKeychain(ctx context.Context, provider string) error
    DeleteKeychain removes only the provider's local entry. A missing entry
    succeeds; removal does not revoke the provider key or change an external
    helper's store.

func EnvironmentVariables(provider string) []string
    EnvironmentVariables returns an owned list of standard variable names in
    priority order. Unknown providers have no standard variables.

func StoreKeychain(ctx context.Context, provider, key string) error
    StoreKeychain replaces the provider's local entry in the unlocked OS store.
    It never changes the OS store's lock state or persists a plaintext fallback.

func Validate(key string) (string, error)
    Validate trims surrounding whitespace and rejects empty, oversized,
    or multiline credentials. Its errors never contain the supplied value.


TYPES

type Config struct {
	Source   Source
	Variable string
	// Has unexported fields.
}
    Config selects a credential source without containing or caching secret
    values. Variable optionally selects one environment variable. Callback
    captures remain shared.

func FromFunc(callback func(context.Context) (string, error)) Config
    FromFunc selects a concurrency-safe, application-owned key callback.
    It is invoked per request.

func (c Config) IsZero() bool
    IsZero reports whether the implicit provider environment source is selected.

func (c Config) Resolve(ctx context.Context, account string) (string, error)
    Resolve reads the selected source afresh, honoring cancellation. The default
    checks standard provider variables only; a present invalid value never falls
    back.

func (c Config) Validate() error
    Validate checks configuration without accessing the environment or keychain.

type KeychainError struct {
	State KeychainState
}
    KeychainError identifies a native keychain failure without exposing
    secret values or arbitrary backend diagnostics. Unknown states render as
    unavailable.

func (e *KeychainError) Error() string
    Error returns fixed recovery guidance without echoing unknown state values.

type KeychainState string
    KeychainState describes credential metadata without exposing the credential.

const (
	KeychainPresent     KeychainState = "present"
	KeychainMissing     KeychainState = "missing"
	KeychainLocked      KeychainState = "locked"
	KeychainUnavailable KeychainState = "unavailable"
	KeychainDenied      KeychainState = "denied"
)
func InspectKeychain(ctx context.Context, provider string) (KeychainState, error)
    InspectKeychain reads entry metadata only; it never retrieves credential
    bytes. Missing, locked, denied, and unavailable stores are returned as
    states, not errors.

type Source string
    Source identifies a credential input. The zero value selects provider
    environment variables.

const (
	Callback    Source = "callback"
	None        Source = "none"
	Keychain    Source = "keychain"
	Environment Source = "env"
)
```
