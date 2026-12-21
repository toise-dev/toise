package config

import (
	"strings"
	"testing"
)

func TestValidateAcceptsDelegatingTokensAlone(t *testing.T) {
	cfg := Default()
	cfg.DelegatingTokens = []string{"relay-token"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestLoadDelegatingTokensWithoutAuthTokens(t *testing.T) {
	cfg, err := Load(nil, env(map[string]string{
		"TOISE_DELEGATING_TOKENS": "relay-token",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []string{"relay-token"}; len(cfg.DelegatingTokens) != len(want) || cfg.DelegatingTokens[0] != want[0] {
		t.Errorf("DelegatingTokens = %q, want %q", cfg.DelegatingTokens, want)
	}
}

func TestDelegatingTokenMissingFromConfiguredLists(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*Config)
	}{
		{"auth_tokens", func(c *Config) { c.AuthTokens = []string{"real-token"} }},
		{"read_tokens", func(c *Config) { c.ReadTokens = []string{"real-token"} }},
		{"tenant_tokens", func(c *Config) { c.TenantTokens = []string{"acme:real-token"} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Default()
			tc.mut(&cfg)
			cfg.DelegatingTokens = []string{"ghost-token"}
			err := cfg.Validate()
			if err == nil {
				t.Fatal("want an error for a delegating token held by no configured list, got nil")
			}
			msg := err.Error()
			if !strings.Contains(msg, "delegating_tokens") {
				t.Errorf("error %q does not mention delegating_tokens", msg)
			}
			if strings.Contains(msg, "ghost-token") {
				t.Error("error must not leak the delegating token value")
			}
		})
	}
}
