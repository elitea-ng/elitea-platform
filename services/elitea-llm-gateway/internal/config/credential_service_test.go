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
		"0": 0, "10s": 10 * time.Second, "1h": MaxCredentialCacheTTL, "-1s": DefaultCredentialCacheTTL, "soon": DefaultCredentialCacheTTL,
	} {
		t.Setenv("GATEWAY_CREDENTIAL_CACHE_TTL", value)
		if got := fromEnvDefaults().CredentialCacheTTL; got != want {
			t.Errorf("GATEWAY_CREDENTIAL_CACHE_TTL=%q: %v, want %v", value, got, want)
		}
	}
	if (Config{CredentialTLSCertFile: "a"}).CredentialTLSPartial() != true {
		t.Error("one of three files is not partial")
	}
	if (Config{}).CredentialTLSPartial() || (Config{CredentialTLSCertFile: "a", CredentialTLSKeyFile: "b", CredentialTLSCAFile: "c"}).CredentialTLSPartial() {
		t.Error("none or all three is partial")
	}
}
