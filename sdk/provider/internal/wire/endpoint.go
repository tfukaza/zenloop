package wire

import (
	"errors"
	"net/url"

	"github.com/tfukaza/zenloop/sdk/provider"
)

// ClientBaseURL resolves the API root that a client with a validated connection
// sends to. A gateway supplies its own URL and forbids an override. Otherwise
// the override is returned as given; empty selects the adapter's official
// endpoint.
func ClientBaseURL(connection provider.ConnectionConfig, baseURL string) (string, error) {
	if connection.Gateway != nil {
		if baseURL != "" {
			return "", errors.New("gateway mode forbids base URL overrides")
		}
		baseURL = connection.Gateway.URL
	}
	if err := validateBaseURL(baseURL); err != nil {
		return "", err
	}
	return baseURL, nil
}

func validateBaseURL(baseURL string) error {
	if baseURL == "" {
		return nil
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("base URL must be an HTTP(S) URL without credentials, query, or fragment")
	}
	return nil
}
