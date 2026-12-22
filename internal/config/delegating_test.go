package config

import (
	"slices"
	"strings"
	"testing"
)

func TestValidateRejectsDelegatingTokenHeldByNoList(t *testing.T) {
	cfg := Default()
	cfg.AuthTokens = []string{"real-token"}
	cfg.DelegatingTokens = []string{"ghost-token"}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("want an error for a delegating token held by no token list, got nil")
	}
	if msg := err.Error(); !strings.Contains(msg, "delegating_tokens") {
		t.Errorf("error %q does not mention delegating_tokens", msg)
	}
	if strings.Contains(err.Error(), "ghost-token") {
		t.Error("error must not leak the delegating token value")
	}
}

func TestValidateAcceptsDelegatingTokenFromAnyList(t *testing.T) {
	t.Run("auth_tokens", func(t *testing.T) {
		cfg := Default()
		cfg.AuthTokens = []string{"tok"}
		cfg.DelegatingTokens = []string{"tok"}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate: %v", err)
		}
	})
	t.Run("read_tokens", func(t *testing.T) {
		cfg := Default()
		cfg.ReadTokens = []string{"tok"}
		cfg.DelegatingTokens = []string{"tok"}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate: %v", err)
		}
	})
	t.Run("ingest_tokens", func(t *testing.T) {
		cfg := Default()
		cfg.IngestTokens = []string{"tok"}
		cfg.DelegatingTokens = []string{"tok"}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate: %v", err)
		}
	})
	t.Run("tenant_tokens", func(t *testing.T) {
		cfg := Default()
		cfg.TenantTokens = []string{"acme:tok"}
		cfg.DelegatingTokens = []string{"tok"}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate: %v", err)
		}
	})
	t.Run("tenant_read_tokens", func(t *testing.T) {
		cfg := Default()
		cfg.TenantReadTokens = []string{"acme:tok"}
		cfg.DelegatingTokens = []string{"tok"}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate: %v", err)
		}
	})
	t.Run("tenant_ingest_tokens", func(t *testing.T) {
		cfg := Default()
		cfg.TenantIngestTokens = []string{"acme:tok"}
		cfg.DelegatingTokens = []string{"tok"}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate: %v", err)
		}
	})
}

func TestLoadDelegatingTokensFromEnv(t *testing.T) {
	cfg, err := Load(nil, env(map[string]string{
		"TOISE_DELEGATING_TOKENS": "a, b ,,c",
		"TOISE_AUTH_TOKENS":       "a,b,c",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []string{"a", "b", "c"}; !slices.Equal(cfg.DelegatingTokens, want) {
		t.Errorf("DelegatingTokens = %q, want %q", cfg.DelegatingTokens, want)
	}
}

func TestLoadRejectsDelegatingTokenMissingFromEnvLists(t *testing.T) {
	_, err := Load(nil, env(map[string]string{
		"TOISE_DELEGATING_TOKENS": "ghost",
		"TOISE_AUTH_TOKENS":       "real",
	}))
	if err == nil {
		t.Fatal("want an error when a delegating token is in no token list, got nil")
	}
	if !strings.Contains(err.Error(), "delegating_tokens") {
		t.Errorf("error %q does not mention delegating_tokens", err.Error())
	}
	if strings.Contains(err.Error(), "ghost") {
		t.Error("error must not leak the delegating token value")
	}
}

func TestLoadDelegatingTokensFromYAML(t *testing.T) {
	path := writeFile(t, "auth_tokens: [tok]\ndelegating_tokens: [tok]\n")
	cfg, err := Load([]string{"--config", path}, env(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []string{"tok"}; !slices.Equal(cfg.DelegatingTokens, want) {
		t.Errorf("DelegatingTokens = %q, want %q", cfg.DelegatingTokens, want)
	}
}

func TestDelegatingTokensRequireRestart(t *testing.T) {
	if slices.Contains(ReloadableKeys, "delegating_tokens") {
		t.Error("delegating_tokens must not be reloadable: changing the delegating set must require a restart")
	}
}
