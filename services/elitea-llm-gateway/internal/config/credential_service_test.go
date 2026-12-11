package config

import (
	"testing"
	"time"
)

func TestCredentialServiceConfig(t *testing.T) {
	cfg := fromEnvDefaults()
	if cfg.CredentialServiceAddr != DefaultCredentialServiceAddr || cfg.CredentialCacheTTL != DefaultCredentialCacheTTL {
		t.Fatalf("defaults = %q %v", cfg.CredentialServiceAddr, cfg.CredentialCacheTTL)
	}
	for value, want := range map[string]time.Duration{
		"": DefaultCredentialCacheTTL, "0": 0, "10s": 10 * time.Second, "1h": MaxCredentialCacheTTL,
	} {
		got, err := CredentialCacheTTLFromEnv(func(string) (string, bool) { return value, true })
		if err != nil || got != want {
			t.Errorf("GATEWAY_CREDENTIAL_CACHE_TTL=%q: %v %v, want %v", value, got, err, want)
		}
	}
	for _, bad := range []string{"off", "30", "-1s", "soon"} {
		if _, err := CredentialCacheTTLFromEnv(func(string) (string, bool) { return bad, true }); err == nil {
			t.Errorf("GATEWAY_CREDENTIAL_CACHE_TTL=%q was accepted", bad)
		}
	}
	t.Setenv("GATEWAY_CREDENTIAL_CACHE_TTL", "off")
	if _, err := FromEnv(); err == nil {
		t.Error("FromEnv accepted GATEWAY_CREDENTIAL_CACHE_TTL=off")
	}
}
