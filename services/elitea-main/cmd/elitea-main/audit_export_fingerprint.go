package main

// audit-export fingerprint: reads an API key or token from standard input
// and prints its keyed fingerprint, the value an operator pins in
// main.auditExport.allowedTargets[].credentialFingerprints for a host shared
// by every tenant of a vendor (ADR-0058 E4.2, issue 2389). The fingerprint
// is HMAC-SHA256 under the deployment HMAC key
// (ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE), never a plain hash, so a
// guessable key is not exposed by it. It prints only the fingerprint, never
// the input, and exits 1 without the key or without input. It runs and
// exits, and never starts the service.

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

const (
	auditExportCommand            = "audit-export"
	auditExportFingerprintCommand = "fingerprint"
	// maxFingerprintInput bounds the credential read from standard input.
	maxFingerprintInput = 16 << 10
)

func runAuditExportFingerprint(lookup func(string) (string, bool), stdin io.Reader, stdout, stderr io.Writer) int {
	name := auditExportCommand + " " + auditExportFingerprintCommand
	set := keys.Load(keys.Config{Lookup: lookup, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), QuietMissing: true})
	key, err := auditexport.NewestDigestKey(set)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: no valid deployment HMAC key in %s\n", name, keys.HMACKeyFileEnv)
		return 1
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, maxFingerprintInput+1))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: read standard input: %v\n", name, err)
		return 1
	}
	if len(raw) > maxFingerprintInput {
		_, _ = fmt.Fprintf(stderr, "%s: the input is longer than %d bytes\n", name, maxFingerprintInput)
		return 1
	}
	credential := bytes.TrimSpace(raw)
	if len(credential) == 0 {
		_, _ = fmt.Fprintf(stderr, "%s: give the API key or token on standard input\n", name)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, auditexport.CredentialFingerprint(key, credential))
	return 0
}
