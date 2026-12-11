// Package vaultring composes elitea-main's one vault master key ring from the
// process configuration (issue 2956).
//
// Three settings can supply the master key, and they used to be read in
// several places with several encodings, which is how two readers came to
// disagree about one database (#399). This package is now the only reader of
// all three, and every vault reader and writer in elitea-main takes the ring
// it returns:
//
//   - ELITEA_VAULT_KEYRING_FILE, the mounted key-ring file (libs/go/vaultkey).
//     It wins when it is set.
//   - SECRETS_MASTER_KEY, one key in the environment. Supported for one more
//     release as the one-key ring {legacy}. Beside the file it must equal the
//     ring's legacy key, or start-up is refused.
//   - ELITEA_VAULT_MASTER_KEY_FILE, the older one-key file of the
//     Configurations reader, folded in as {legacy} under the same rule.
//
// The rule of the ring, decided by the owner on #2956: the active kid must be
// legacy unless ELITEA_VAULT_KEYRING_GATEWAY_DETACHED is true. An LLM gateway
// older than #2974 opens project vaults with SECRETS_MASTER_KEY alone and
// ignores the kid, so a project key wrapped under another kid is unreadable
// to it. From #2974 the gateway reads no project vault (it asks elitea-main),
// but elitea-main rolls out first and cannot see which gateway release runs,
// so the operator sets the variable once every gateway replica is new.
//
// The ring no longer has to hold legacy (issue 2957): every store names the
// kid of its rows (internal/vaultseal), and start-up refuses a ring that lacks
// a kid any stored row still names (cmd/elitea-main, refuseUnknownVaultKeyIDs
// and refuseRetiredSealKeyIDs). With the gateway attached, legacy is the
// active kid and so is in the ring anyway.
//
// No error of this package carries key material.
package vaultring

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/elitea-ng/elitea-platform/libs/go/secretstrength"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/security/securefile"
)

const (
	// MasterKeyEnvVar is the single master key in the environment.
	MasterKeyEnvVar = "SECRETS_MASTER_KEY"
	// LegacyFileEnvVar is the older one-key file of the Configurations reader.
	LegacyFileEnvVar = "ELITEA_VAULT_MASTER_KEY_FILE"
	// GatewayDetachedEnvVar lets the active kid differ from legacy. Set it only
	// once every LLM gateway replica runs #2974 or later (no project vault).
	GatewayDetachedEnvVar = "ELITEA_VAULT_KEYRING_GATEWAY_DETACHED"

	encodedKeyBytes = 44
	maxPathBytes    = 4096
)

// Source records where a ring came from, for log lines and messages.
type Source string

const (
	SourceNone       Source = ""
	SourceFile       Source = vaultkey.FileEnvVar
	SourceEnv        Source = MasterKeyEnvVar
	SourceLegacyFile Source = LegacyFileEnvVar
)

// Loaded is the outcome of FromEnv.
type Loaded struct {
	// Ring is nil when no source is set (the development opt-out decides
	// whether that may start; cmd/elitea-main/master_key_gate.go).
	Ring   *vaultkey.Ring
	Source Source
	// Warnings are for the start-up log: a deprecated source in use.
	Warnings []string
}

// FromEnv builds the ring from the three settings. lookup is injected so a
// test needs no t.Setenv. Every source that is set is validated, so a
// malformed value fails start-up even when another source wins.
func FromEnv(ctx context.Context, lookup func(string) (string, bool)) (Loaded, error) {
	if lookup == nil {
		return Loaded{}, errors.New("vault key ring: environment lookup is required")
	}
	get := func(name string) string { value, _ := lookup(name); return value }

	detached, err := gatewayDetached(get(GatewayDetachedEnvVar))
	if err != nil {
		return Loaded{}, err
	}
	envKey, err := envMasterKey(get(MasterKeyEnvVar))
	if err != nil {
		return Loaded{}, err
	}
	defer clear(envKey)
	legacyFileKey, err := legacyFileMasterKey(get(LegacyFileEnvVar))
	if err != nil {
		return Loaded{}, err
	}
	defer clear(legacyFileKey)
	if envKey != nil && legacyFileKey != nil && !sameKey(envKey, legacyFileKey) {
		return Loaded{}, fmt.Errorf("%s and %s hold different keys; one deployment has one vault master key",
			LegacyFileEnvVar, MasterKeyEnvVar)
	}

	var loaded Loaded
	if path := get(vaultkey.FileEnvVar); path != "" {
		ring, err := vaultkey.FileSource{Path: path}.Load(ctx)
		if err != nil {
			return Loaded{}, fmt.Errorf("vault key ring: %w", err)
		}
		for _, single := range []struct {
			name string
			key  []byte
		}{{MasterKeyEnvVar, envKey}, {LegacyFileEnvVar, legacyFileKey}} {
			if single.key == nil {
				continue
			}
			if !ring.Has(vaultkey.LegacyKeyID) || !ring.HoldsKey(vaultkey.LegacyKeyID, single.key) {
				ring.Destroy()
				return Loaded{}, fmt.Errorf("%s is set beside %s and is not the ring's %q key; "+
					"remove %s, or make it the %q key of the ring",
					single.name, vaultkey.FileEnvVar, vaultkey.LegacyKeyID, single.name, vaultkey.LegacyKeyID)
			}
		}
		loaded = Loaded{Ring: ring, Source: SourceFile}
		if envKey != nil {
			loaded.Warnings = append(loaded.Warnings, fmt.Sprintf(
				"%s is set beside %s; it matches the ring's %q key, as it must (a different key stops start-up), "+
					"and the ring is what is read; remove the variable from the environment",
				MasterKeyEnvVar, vaultkey.FileEnvVar, vaultkey.LegacyKeyID))
		}
	} else {
		single, source := envKey, SourceEnv
		if single == nil {
			single, source = legacyFileKey, SourceLegacyFile
		}
		if single == nil {
			return Loaded{}, nil
		}
		ring, err := vaultkey.Single(vaultkey.LegacyKeyID, single)
		if err != nil {
			return Loaded{}, fmt.Errorf("%s: %w", source, err)
		}
		loaded = Loaded{Ring: ring, Source: source}
		if source == SourceEnv {
			loaded.Warnings = append(loaded.Warnings, fmt.Sprintf(
				"the vault master key is read from %s, which every process that can read this one's environment can see; "+
					"move it to a mounted key-ring file (%s) — the variable stays supported for one more release",
				MasterKeyEnvVar, vaultkey.FileEnvVar))
		}
	}
	if err := checkRules(loaded.Ring, detached); err != nil {
		loaded.Ring.Destroy()
		return Loaded{}, err
	}
	return loaded, nil
}

// checkRules applies the interim rule in the package comment.
func checkRules(ring *vaultkey.Ring, detached bool) error {
	if ring.Active() != vaultkey.LegacyKeyID && !detached {
		return fmt.Errorf("the vault key ring's active key id is %q, not %q, and an LLM gateway older than #2974 opens project vaults "+
			"with %s only, so it could not read a project key wrapped under %q; keep %q active "+
			"until every gateway replica runs #2974 or later (it reads no project vault), then set %s=true",
			ring.Active(), vaultkey.LegacyKeyID, MasterKeyEnvVar, ring.Active(), vaultkey.LegacyKeyID, GatewayDetachedEnvVar)
	}
	return nil
}

func gatewayDetached(value string) (bool, error) {
	switch value {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be true or false", GatewayDetachedEnvVar)
	}
}

// envMasterKey validates SECRETS_MASTER_KEY and returns its 44-character
// encoding. A CR or LF (a key copied from a file) is accepted and dropped, as
// it always was: the base64 decoders on both sides of this database ignore it.
// A space or a tab is refused (#412).
func envMasterKey(value string) ([]byte, error) {
	if value == "" {
		return nil, nil
	}
	if secretstrength.Burned(value) {
		return nil, fmt.Errorf("%[1]s holds a key that was published in the source repository and must be treated as known; "+
			"replace it: while the LLM gateway reads %[1]s, re-wrap the stored project keys under a new key with "+
			"deploy/scripts/rewrap-centry-vault.py --from-key-file --to-key-file and give every service the new key; "+
			"once every LLM gateway replica runs a release that reads no project vault (#2974), set %[2]s=true, "+
			"add a new key id to the ring and run `elitea-main vault rotate` "+
			"(docs: /deployment/vault-key-rotation-runbook)", MasterKeyEnvVar, GatewayDetachedEnvVar)
	}
	trimmed := strings.NewReplacer("\r", "", "\n", "").Replace(value)
	if len(trimmed) != encodedKeyBytes {
		return nil, fmt.Errorf("%s is set and malformed: supply a base64url-encoded 32-byte Fernet key "+
			"with no stray spaces or tabs", MasterKeyEnvVar)
	}
	encoded := []byte(trimmed)
	if !validKey(encoded) {
		clear(encoded)
		return nil, fmt.Errorf("%s is set and malformed: supply a base64url-encoded 32-byte Fernet key "+
			"with no stray spaces or tabs", MasterKeyEnvVar)
	}
	return encoded, nil
}

// legacyFileMasterKey reads ELITEA_VAULT_MASTER_KEY_FILE under the owner-only
// file rule it always had.
func legacyFileMasterKey(path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) > maxPathBytes ||
		path != strings.TrimSpace(path) || strings.ContainsAny(path, "\x00\r\n") {
		return nil, fmt.Errorf("%s is invalid", LegacyFileEnvVar)
	}
	contents, err := securefile.Read(path, encodedKeyBytes, securefile.PrivateMaterial)
	if err != nil {
		return nil, fmt.Errorf("%s: load the vault master key: %w", LegacyFileEnvVar, err)
	}
	if !validKey(contents) {
		clear(contents)
		return nil, fmt.Errorf("%s does not hold a Fernet key", LegacyFileEnvVar)
	}
	return contents, nil
}

// validKey reports whether encoded is a key a ring accepts. The ring built to
// check it is destroyed at once, so no copy of the key outlives the check.
func validKey(encoded []byte) bool {
	ring, err := vaultkey.Single(vaultkey.LegacyKeyID, encoded)
	if err != nil {
		return false
	}
	ring.Destroy()
	return true
}

func sameKey(a, b []byte) bool {
	ring, err := vaultkey.Single(vaultkey.LegacyKeyID, a)
	if err != nil {
		return false
	}
	defer ring.Destroy()
	return ring.HoldsKey(vaultkey.LegacyKeyID, b)
}

// cache holds one outcome per distinct configuration, keyed by a digest of
// the four settings (the digest, not the values, so no key is a map key).
var (
	cacheMu sync.Mutex
	cache   = map[[sha256.Size]byte]cached{}
)

type cached struct {
	loaded Loaded
	err    error
}

// Current is FromEnv, computed once per distinct configuration: the key-ring
// file is read at start-up and not again per request, while a test that
// changes the environment gets a fresh answer. Start-up (cmd/elitea-main)
// calls it first and stops on its error, so every later caller with the same
// environment sees the same ring. Callers must not Destroy the returned ring;
// take Clone when a component owns one.
func Current(lookup func(string) (string, bool)) (Loaded, error) {
	if lookup == nil {
		return Loaded{}, errors.New("vault key ring: environment lookup is required")
	}
	digest := sha256.New()
	for _, name := range []string{vaultkey.FileEnvVar, MasterKeyEnvVar, LegacyFileEnvVar, GatewayDetachedEnvVar} {
		value, present := lookup(name)
		// A hash.Hash write never fails.
		_, _ = fmt.Fprintf(digest, "%s\x00%t\x00%d\x00", name, present, len(value))
		_, _ = digest.Write([]byte(value))
	}
	var key [sha256.Size]byte
	digest.Sum(key[:0])

	cacheMu.Lock()
	defer cacheMu.Unlock()
	if hit, ok := cache[key]; ok {
		return hit.loaded, hit.err
	}
	loaded, err := FromEnv(context.Background(), lookup)
	cache[key] = cached{loaded: loaded, err: err}
	return loaded, err
}
