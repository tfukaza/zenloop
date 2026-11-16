package providerutil

import (
	"fmt"
	"net/url"
	"strings"
)

func Validate(model, baseURL string, maxTokens int) (int, error) {
	if strings.TrimSpace(model) == "" {
		return 0, fmt.Errorf("model ID is required")
	}
	if baseURL != "" {
		u, err := url.Parse(baseURL)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return 0, fmt.Errorf("base URL must be an HTTP(S) URL without credentials, query, or fragment")
		}
	}
	if maxTokens == 0 {
		maxTokens = 4096
	}
	if maxTokens < 1 {
		return 0, fmt.Errorf("max output tokens must be positive")
	}
	return maxTokens, nil
}
