package main

// checkpoint-public-keys: prints the public half of the mounted security
// signal signing key as a FormatEd25519Public key file, the file a receiver
// of the audit export verifies signed chain checkpoints with
// (tools/audit-export-verify, ADR-0058 E4.8b, issue 2663). It reads
// ELITEA_SECURITY_SIGNALS_SIGNING_KEY_FILE like the server, prints only
// public keys, and exits 1 when the key is missing or invalid. It runs and
// exits, and never starts the service.

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

const checkpointPublicKeysCommand = "checkpoint-public-keys"

func runCheckpointPublicKeys(lookup func(string) (string, bool), stdout, stderr io.Writer) int {
	set := keys.Load(keys.Config{Lookup: lookup, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), QuietMissing: true})
	public, err := set.Signer().PublicKeys()
	if err != nil || len(public) == 0 {
		_, _ = fmt.Fprintf(stderr, "%s: no valid signing key in %s\n", checkpointPublicKeysCommand, keys.SigningKeyFileEnv)
		return 1
	}
	type entry struct {
		ID        string `json:"id"`
		PublicKey string `json:"public_key"`
		Created   string `json:"created"`
	}
	doc := struct {
		Keys []entry `json:"keys"`
	}{}
	for _, k := range public {
		der, err := x509.MarshalPKIXPublicKey(k.Key)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "%s: key %s: %v\n", checkpointPublicKeysCommand, k.ID, err)
			return 1
		}
		doc.Keys = append(doc.Keys, entry{
			ID:        k.ID,
			PublicKey: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
			Created:   k.Created.UTC().Format(time.RFC3339),
		})
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", checkpointPublicKeysCommand, err)
		return 1
	}
	return 0
}

// verifyChainLinkKeys are the checkpoint public keys the security audit
// verifier checks a chain re-anchor with (ADR-0058 E4.15b): the mounted
// signing key's, read like the server reads it. Without a valid key it is
// nil, and a re-anchored break is still reported as a break.
func verifyChainLinkKeys(lookup func(string) (string, bool)) chainlink.KeySource {
	set := keys.Load(keys.Config{Lookup: lookup, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), QuietMissing: true})
	if _, err := set.EpochLinkPublicKeys(); err != nil {
		return nil
	}
	return set
}
