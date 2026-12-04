package main

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func strongTestOBOSecret(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

func TestInternalOBOKeyFromEnvFailClosedInNonDevProfile(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"oidc_missing_key", map[string]string{"OIDC_ISSUER_URL": "https://idp.example.com"}},
		{"auth_file_missing_key", map[string]string{"ELITEA_AUTH_CONFIG_FILE": "/etc/elitea/auth.yml"}},
		{"production_mode_missing_key", map[string]string{"ELITEA_DEPLOYMENT_MODE": "production"}},
		{"saas_kind_missing_key", map[string]string{"ELITEA_DEPLOYMENT_KIND": "saas"}},
		{"runtime_enabled_missing_key", map[string]string{"ELITEA_RUNTIME_ENABLED": "true"}},
		{"ephemeral_opt_out_refused_in_production", map[string]string{
			"ELITEA_DEPLOYMENT_MODE":       "production",
			"ELITEA_ALLOW_EPHEMERAL_OBO_KEY": "true",
		}},
		{"weak_explicit_key_refused", map[string]string{
			"ELITEA_INTERNAL_OBO_SIGNING_KEY": "changeme-too-short",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := internalOBOKeyFromEnv(envMap(tc.env)); err == nil {
				t.Fatalf("expected fail-closed startup error for %s, got nil", tc.name)
			}
		})
	}
}

func TestInternalOBOKeyFromEnvAcceptsStrongExplicitKeyAndFile(t *testing.T) {
	secret := strongTestOBOSecret(t)
	key, warn, err := internalOBOKeyFromEnv(envMap(map[string]string{
		"OIDC_ISSUER_URL":                 "https://idp.example.com",
		"ELITEA_INTERNAL_OBO_SIGNING_KEY": secret,
	}))
	if err != nil || warn != "" || len(key) < internalOBOMinKeyBytes {
		t.Fatalf("explicit key: len=%d warn=%q err=%v", len(key), warn, err)
	}

	keyPath := filepath.Join(t.TempDir(), "obo.key")
	if err := os.WriteFile(keyPath, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keyFromFile, warnFile, err := internalOBOKeyFromEnv(envMap(map[string]string{
		"ELITEA_DEPLOYMENT_MODE":               "production",
		"ELITEA_INTERNAL_OBO_SIGNING_KEY_FILE": keyPath,
	}))
	if err != nil || warnFile != "" || string(keyFromFile) != string(key) {
		t.Fatalf("key file: match=%v warn=%q err=%v", string(keyFromFile) == string(key), warnFile, err)
	}

	// Local dev without flags emits a warning and generates an ephemeral 32-byte key.
	ephemeralKey, devWarn, err := internalOBOKeyFromEnv(envMap(map[string]string{}))
	if err != nil || len(ephemeralKey) < internalOBOMinKeyBytes || !strings.Contains(devWarn, "ephemeral") {
		t.Fatalf("dev fallback: len=%d warn=%q err=%v", len(ephemeralKey), devWarn, err)
	}
}
