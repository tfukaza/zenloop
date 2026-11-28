package provider

import (
	"context"
	"net/http"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
)

func TestConnectionValidation(t *testing.T) {
	env := credential.Config{Source: credential.Environment, Variable: "GATEWAY_TOKEN"}
	for _, tc := range []struct {
		name, url string
		auth      credential.Config
		valid     bool
	}{
		{"remote HTTPS", "https://gateway.example/openai/v1", env, true},
		{"IPv4 local", "http://127.0.0.1:8080/api", credential.Config{Source: credential.None}, true},
		{"IPv6 local", "http://[::1]:8080/api", credential.Config{Source: credential.None}, true},
		{"remote HTTP", "http://gateway.example", env, false},
		{"remote no auth", "https://gateway.example", credential.Config{Source: credential.None}, false},
		{"DNS localhost is not literal", "http://localhost:8080", env, false},
		{"missing auth", "https://gateway.example", credential.Config{}, false},
		{"keychain", "https://gateway.example", credential.Config{Source: credential.Keychain, Store: "test-service"}, true},
		{"keychain variable", "https://gateway.example", credential.Config{Source: credential.Keychain, Variable: "X"}, false},
		{"missing env name", "https://gateway.example", credential.Config{Source: credential.Environment}, false},
		{"invalid env name", "https://gateway.example", credential.Config{Source: credential.Environment, Variable: "A=B"}, false},
		{"userinfo", "https://secret@gateway.example", env, false},
		{"query", "https://gateway.example?secret=value", env, false},
		{"empty query", "https://gateway.example?", env, false},
		{"fragment", "https://gateway.example#secret", env, false},
		{"empty hostname", "https://:443", env, false},
		{"relative", "/api", env, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ConnectionConfig{Gateway: &GatewayConfig{URL: tc.url, Credential: tc.auth}}
			if err := cfg.Validate(); (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
		})
	}

	for _, cfg := range []ConnectionConfig{
		{Credential: credential.Config{Source: credential.None}},
		{Credential: credential.Config{Source: "command"}},
		{Gateway: &GatewayConfig{URL: "https://gateway.example", Credential: env}, Credential: credential.Config{Source: credential.Keychain, Store: "test-service"}},
	} {
		if cfg.Validate() == nil {
			t.Fatal("invalid selection accepted")
		}
	}
}
func TestConnectionSnapshot(t *testing.T) {
	source := ConnectionConfig{Gateway: &GatewayConfig{URL: "https://gateway.example/google", Credential: credential.Config{Source: credential.Environment, Variable: "TOKEN"}}}
	copy := source.Clone()
	source.Gateway.URL = "https://changed.example"
	source.Gateway.Credential.Variable = "OTHER"
	if copy.Gateway.URL != "https://gateway.example/google" || copy.Gateway.Credential.Variable != "TOKEN" {
		t.Fatal("snapshot aliases input")
	}
}

func TestCustomAuthenticationConfiguration(t *testing.T) {
	auth := func(context.Context, *http.Request) error { return nil }
	for _, c := range []ConnectionConfig{
		{Authenticate: auth},
		{Gateway: &GatewayConfig{URL: "https://gateway.example", Authenticate: auth}},
	} {
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []ConnectionConfig{
		{Authenticate: auth, Credential: credential.Config{Source: credential.Environment}},
		{Authenticate: auth, Gateway: &GatewayConfig{URL: "https://gateway.example", Authenticate: auth}},
		{Gateway: &GatewayConfig{URL: "https://gateway.example", Authenticate: auth, Credential: credential.Config{Source: credential.Keychain, Store: "test-service"}}},
		{Credential: credential.FromFunc(nil)},
	} {
		if c.Validate() == nil {
			t.Fatal("conflicting or nil auth accepted")
		}
	}
}
