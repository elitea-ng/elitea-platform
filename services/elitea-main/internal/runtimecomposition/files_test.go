package runtimecomposition

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadEd25519PrivateKeyAcceptsOnlyBoundedPKCS8File(t *testing.T) {
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "signing-key.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadEd25519PrivateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Equal(privateKey) {
		t.Fatal("loaded signing key changed")
	}

	oversize := filepath.Join(root, "oversize.pem")
	if err := os.WriteFile(oversize, make([]byte, maxSigningKeyFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadEd25519PrivateKey(oversize); err == nil {
		t.Fatal("oversize signing key file was accepted")
	}
}
