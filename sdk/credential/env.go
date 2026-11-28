package credential

import (
	"context"
	"errors"
	"os"
)

// Source identifies a credential input.
type Source string

const (
	Callback    Source = "callback"
	None        Source = "none"
	Keychain    Source = "keychain"
	Environment Source = "env"
)

// Config selects a credential source without containing or caching secret values.
// Variable optionally selects one environment variable. Callback captures remain shared.
type Config struct {
	Source   Source
	Variable string
	Store    KeychainStore
	callback func(context.Context) (string, error)
}

// Validate checks configuration without accessing the environment or keychain.
func (c Config) Validate() error {
	if (c.Source == Keychain) != (c.Store != "") {
		return errors.New("native keychain credentials require an explicit store")
	}
	switch c.Source {
	case "", Keychain, None, Callback:
		if c.Variable != "" {
			return errors.New("credential variable requires env source")
		}
	case Environment:
		if c.Variable != "" && !validEnvironmentName(c.Variable) {
			return errors.New("credential env source requires a valid variable name")
		}
	default:
		return errors.New("unsupported credential source")
	}
	if c.Source == Callback && c.callback == nil {
		return errors.New("credential callback is required")
	}
	return nil
}

// FromFunc selects a concurrency-safe, application-owned key callback. It is invoked per request.
func FromFunc(callback func(context.Context) (string, error)) Config {
	return Config{Source: Callback, callback: callback}
}

// IsZero reports whether a credential source was supplied.
func (c Config) IsZero() bool {
	return c.Source == "" && c.Variable == "" && c.Store == "" && c.callback == nil
}

// Resolve reads the selected source afresh, honoring cancellation.
func (c Config) Resolve(ctx context.Context, account string) (string, error) {
	if err := checkContext(ctx); err != nil {
		return "", err
	}
	if err := c.Validate(); err != nil {
		return "", err
	}
	if c.Source == "" {
		return "", errors.New("credential source is required")
	}
	if c.Source == Keychain {
		return c.Store.read(ctx, account)
	}
	if c.Source == Callback {
		value, err := c.callback(ctx)
		if err != nil {
			return "", sourceFailure{err}
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return Validate(value)
	}
	if c.Source == None {
		return "", nil
	}
	if c.Variable != "" {
		value, ok := os.LookupEnv(c.Variable)
		if !ok {
			return "", errors.New("credential environment variable is missing")
		}
		return Validate(value)
	}
	for _, name := range EnvironmentVariables(account) {
		if value, ok := os.LookupEnv(name); ok {
			return Validate(value)
		}
	}
	return "", errors.New("provider credential environment variable is missing")
}

type sourceFailure struct{ cause error }

func (e sourceFailure) Error() string { return "credential callback failed" }
func (e sourceFailure) Unwrap() error { return e.cause }

// EnvironmentVariables returns an owned list of standard variable names in
// priority order. Unknown providers have no standard variables.
func EnvironmentVariables(provider string) []string {
	switch provider {
	case "openai":
		return []string{"OPENAI_API_KEY"}
	case "anthropic":
		return []string{"ANTHROPIC_API_KEY"}
	case "google":
		return []string{"GOOGLE_API_KEY", "GEMINI_API_KEY"}
	case "openrouter":
		return []string{"OPENROUTER_API_KEY"}
	case "typesafe":
		return []string{"TYPESAFE_API_KEY"}
	case "inception":
		return []string{"INCEPTION_API_KEY"}
	default:
		return nil
	}
}

func validEnvironmentName(name string) bool {
	if name == "" {
		return false
	}
	for i, c := range name {
		if c != '_' && !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') && !(i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
