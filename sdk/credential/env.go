package credential

import (
	"errors"
	"os"
)

func (c Config) lookupEnvironment(account string) (string, error) {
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
