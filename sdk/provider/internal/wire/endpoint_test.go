package wire_test

import (
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

func TestClientBaseURL(t *testing.T) {
	direct := provider.EnvironmentConnection()
	const invalidBaseURL = "base URL must be an HTTP(S) URL without credentials, query, or fragment"
	for _, tc := range []struct {
		name, baseURL, want, wantErr string
		gateway                      string
	}{
		{name: "official endpoint"},
		{name: "override", baseURL: "http://127.0.0.1:8080/v1/", want: "http://127.0.0.1:8080/v1/"},
		{name: "gateway", gateway: "https://gateway.example/route", want: "https://gateway.example/route"},
		{name: "gateway override", gateway: "https://gateway.example/route", baseURL: "https://other.example", wantErr: "gateway mode forbids base URL overrides"},
		{name: "scheme", baseURL: "ftp://provider.example", wantErr: invalidBaseURL},
		{name: "relative", baseURL: "/v1", wantErr: invalidBaseURL},
		{name: "credentials", baseURL: "https://user@provider.example", wantErr: invalidBaseURL},
		{name: "query", baseURL: "https://provider.example?key=value", wantErr: invalidBaseURL},
		{name: "empty query", baseURL: "https://provider.example?", wantErr: invalidBaseURL},
		{name: "fragment", baseURL: "https://provider.example#part", wantErr: invalidBaseURL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			connection := direct
			if tc.gateway != "" {
				connection = provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: tc.gateway, Credential: credential.Config{Source: credential.Environment, Variable: "GATEWAY_TOKEN"}}}
			}
			baseURL, err := wire.ClientBaseURL(connection, tc.baseURL)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || baseURL != tc.want {
				t.Fatalf("base URL = %q, %v; want %q", baseURL, err, tc.want)
			}
		})
	}
}
