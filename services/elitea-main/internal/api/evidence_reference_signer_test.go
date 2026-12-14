package api

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

type verifyOnlyKeys struct{}

func (verifyOnlyKeys) ReferencePublicKeys() ([]securitysignal.LinkPublicKey, error) { return nil, nil }

type signingKeys struct{ verifyOnlyKeys }

func (signingKeys) SignReference(func(string) []byte) (securitysignal.LinkSignature, error) {
	return securitysignal.LinkSignature{}, nil
}

// The signal detail's evidence reference signer (ADR-0058 E5.4b): the key
// source when it signs; a verify-only source yields none and says so once,
// at composition, so a drawer without its link has a cause in the logs.
func TestEvidenceReferenceSignerSaysWhenTheKeysCannotSign(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	if evidenceReferenceSigner(nil) != nil || logs.Len() != 0 {
		t.Fatalf("no key source: want no signer and no log, got %q", logs.String())
	}
	if evidenceReferenceSigner(signingKeys{}) == nil || logs.Len() != 0 {
		t.Fatalf("a signing source: want it as the signer and no log, got %q", logs.String())
	}
	if evidenceReferenceSigner(verifyOnlyKeys{}) != nil {
		t.Fatal("a verify-only source must yield no signer")
	}
	if !strings.Contains(logs.String(), "cannot sign") || !strings.Contains(logs.String(), "verifyOnlyKeys") {
		t.Fatalf("a verify-only source must be logged with its type, got %q", logs.String())
	}
}
