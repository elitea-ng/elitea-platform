package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

// ADR-0058 E4.8b: the command prints a public key file the receiver's
// script and keys.ParsePublic read, with no private material, and fails
// without a signing key.
func TestCheckpointPublicKeysPrintsOnlyThePublicKey(t *testing.T) {
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := json.Marshal(map[string]any{"keys": []map[string]string{{
		"id": "cp-1", "created": "2026-12-01T00:00:00Z",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	}}})
	path := filepath.Join(t.TempDir(), "signing.json")
	if err := os.WriteFile(path, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	lookup := func(name string) (string, bool) {
		if name == keys.SigningKeyFileEnv {
			return path, true
		}
		return "", false
	}
	var out, errOut bytes.Buffer
	if code := runCheckpointPublicKeys(lookup, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if strings.Contains(out.String(), "PRIVATE") {
		t.Fatal("the output holds private key material")
	}
	parsed, err := keys.ParsePublic(out.Bytes())
	if err != nil || len(parsed) != 1 || parsed[0].ID != "cp-1" || !parsed[0].Key.Equal(private.Public()) {
		t.Fatalf("parsed %+v, %v", parsed, err)
	}
	if code := runCheckpointPublicKeys(func(string) (string, bool) { return "", false }, &out, &errOut); code != 1 {
		t.Fatalf("without a key: exit %d, want 1", code)
	}
}
