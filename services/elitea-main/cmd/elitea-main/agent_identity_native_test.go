package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentidentity/eliteanative"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentidentity"
)

func agentAssertionRevision(modes ...agentidentity.IdentityMode) profile.PolicyRevision {
	return profile.PolicyRevision{ID: "2026-10-r1", Document: profile.PolicyDocument{
		Schema: profile.PolicySchemaV1, AllowedIdentityModes: modes,
		MaxMandateTTLSeconds: 3600, AuditBacklogAlertThreshold: 100}}
}

func writeAgentTestKey(t *testing.T, dir, name string, key any) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func agentAssertionEnv(t *testing.T) (map[string]string, string, *ecdsa.PrivateKey) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	path := writeAgentTestKey(t, dir, "agent.pem", key)
	return map[string]string{
		"DEPLOYMENT_URL": "https://elitea.example.com",
		eliteanative.EnvConfig: fmt.Sprintf(`{"keys":[{"kid":"agent-es-1","alg":"ES256","file":%q}],
			"relying_parties":[{"id":"aws","audience":"sts.amazonaws.com","claims_profile":"aws"}]}`, path),
	}, dir, key
}

// Flag off and no configuration: only the configuration variable is read,
// and no route is mounted.
func TestEliteaNativeIsNotBuiltWithTheFlagOff(t *testing.T) {
	got, err := eliteaNativeAgentIdentityAtBoot(context.Background(), profile.LegacyAdmission(false), profile.PolicyRevision{},
		func(name string) (string, bool) {
			if name != eliteanative.EnvConfig {
				t.Fatalf("flag off read %s", name)
			}
			return "", false
		}, nil, objectids.ProjectIDFromTestNumber(1), nil)
	if err != nil || got.Provider != nil || got.WellKnown != nil || got.Delegation != nil {
		t.Fatalf("flag off built %+v, %v", got, err)
	}
}

// Flag off with a configured ring: the delegation signer and the JWKS only
// (ADR-0044 decision 4); the provider does not join the registry.
func TestEliteaNativeFlagOffBuildsTheDelegationSignerOnly(t *testing.T) {
	env, _, _ := agentAssertionEnv(t)
	got, err := eliteaNativeAgentIdentityAtBoot(context.Background(), profile.LegacyAdmission(false), profile.PolicyRevision{}, lookupOf(env), nil, objectids.ProjectIDFromTestNumber(1), nil)
	if err != nil || got.Provider != nil || got.WellKnown == nil || got.Delegation == nil {
		t.Fatalf("flag off with a ring: %+v, %v", got, err)
	}
	if got.Delegation.Issuer() != "https://elitea.example.com/agent-issuer" {
		t.Fatalf("issuer = %q", got.Delegation.Issuer())
	}
}

// Governed with a ring and no relying party: delegation only.
func TestEliteaNativeDelegationOnlyRingBuildsNoProvider(t *testing.T) {
	revision := agentAssertionRevision(agentidentity.IdentityModeEliteaNative)
	env, _, _ := agentAssertionEnv(t)
	env[eliteanative.EnvConfig] = strings.Replace(env[eliteanative.EnvConfig],
		`[{"id":"aws","audience":"sts.amazonaws.com","claims_profile":"aws"}]`, `[]`, 1)
	got, err := eliteaNativeAgentIdentityAtBoot(context.Background(), profile.GovernedAdmission(revision), revision, lookupOf(env), nil, objectids.ProjectIDFromTestNumber(1), nil)
	if err != nil || got.Provider != nil || got.WellKnown == nil || got.Delegation == nil {
		t.Fatalf("delegation-only ring: %+v, %v", got, err)
	}
}

// Flag on without a relying party, or with a revision that does not allow
// elitea_native: not built, no key loaded.
func TestEliteaNativeIsNotBuiltWithoutConfigurationOrPolicy(t *testing.T) {
	revision := agentAssertionRevision(agentidentity.IdentityModeEliteaNative)
	got, err := eliteaNativeAgentIdentityAtBoot(context.Background(), profile.GovernedAdmission(revision), revision,
		lookupOf(map[string]string{}), nil, objectids.ProjectIDFromTestNumber(1), nil)
	if err != nil || got.Provider != nil || got.WellKnown != nil {
		t.Fatalf("unconfigured built %+v, %v", got, err)
	}
	env, _, _ := agentAssertionEnv(t)
	// A key file that does not exist proves no key is loaded.
	env[eliteanative.EnvConfig] = strings.Replace(env[eliteanative.EnvConfig], "agent.pem", "missing.pem", 1)
	denied := agentAssertionRevision(agentidentity.IdentityModeDedicatedAgent)
	got, err = eliteaNativeAgentIdentityAtBoot(context.Background(), profile.GovernedAdmission(denied), denied, lookupOf(env), nil, objectids.ProjectIDFromTestNumber(1), nil)
	if err != nil || got.Provider != nil || got.WellKnown != nil || got.Delegation != nil {
		t.Fatalf("a revision without elitea_native built %+v, %v", got, err)
	}
}

func TestEliteaNativeIsBuiltWhenConfigured(t *testing.T) {
	revision := agentAssertionRevision(agentidentity.IdentityModeEliteaNative)
	env, _, _ := agentAssertionEnv(t)
	got, err := eliteaNativeAgentIdentityAtBoot(context.Background(), profile.GovernedAdmission(revision), revision, lookupOf(env), nil, objectids.ProjectIDFromTestNumber(1), nil)
	if err != nil || got.Provider == nil || got.WellKnown == nil {
		t.Fatalf("configured: %+v, %v", got, err)
	}
	if got.Provider.Name() != "elitea" {
		t.Fatalf("name = %q", got.Provider.Name())
	}
	// A set but invalid configuration refuses boot.
	env[eliteanative.EnvConfig] = `{"keys":[]}`
	if _, err := eliteaNativeAgentIdentityAtBoot(context.Background(), profile.GovernedAdmission(revision), revision, lookupOf(env), nil, objectids.ProjectIDFromTestNumber(1), nil); !errors.Is(err, eliteanative.ErrInvalidConfig) {
		t.Fatalf("err = %v", err)
	}
}

// Acceptance (negative): a configuration that reuses the command signing
// key (which also signs code-sandbox owner grants) refuses boot, by key id,
// by file and by key material.
func TestEliteaNativeRefusesBootWhenItReusesAnotherPurposesKey(t *testing.T) {
	revision := agentAssertionRevision(agentidentity.IdentityModeEliteaNative)
	boot := func(env map[string]string) error {
		_, err := eliteaNativeAgentIdentityAtBoot(context.Background(), profile.GovernedAdmission(revision), revision, lookupOf(env), nil, objectids.ProjectIDFromTestNumber(1), nil)
		return err
	}
	_, commandKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	env, dir, _ := agentAssertionEnv(t)
	env["ELITEA_RUNTIME_SIGNING_KEY_ID"] = "agent-es-1"
	env["ELITEA_RUNTIME_SIGNING_KEY_FILE"] = writeAgentTestKey(t, dir, "command.pem", commandKey)
	if err := boot(env); !errors.Is(err, eliteanative.ErrKeyReuse) {
		t.Fatalf("the command signing key id: err = %v", err)
	}

	env, dir, _ = agentAssertionEnv(t)
	agentFile := filepath.Join(dir, "agent.pem")
	env["ELITEA_RUNTIME_SIGNING_KEY_ID"] = "command-1"
	env["ELITEA_RUNTIME_SIGNING_KEY_FILE"] = agentFile
	if err := boot(env); !errors.Is(err, eliteanative.ErrKeyReuse) {
		t.Fatalf("the command signing key file: err = %v", err)
	}

	// The same EC material in another file, as the code owner TLS identity.
	env, dir, key := agentAssertionEnv(t)
	env["ELITEA_RUNTIME_CODE_OWNER_RECOVERY_CONFIG"] = fmt.Sprintf(`{"private_key_path":%q}`, writeAgentTestKey(t, dir, "tls.pem", key))
	if err := boot(env); !errors.Is(err, eliteanative.ErrKeyReuse) || !strings.Contains(err.Error(), "code owner TLS") {
		t.Fatalf("the code owner TLS key material: err = %v", err)
	}

	// Distinct keys of every other purpose boot.
	env, dir, _ = agentAssertionEnv(t)
	env["ELITEA_RUNTIME_SIGNING_KEY_ID"] = "command-1"
	env["ELITEA_RUNTIME_SIGNING_KEY_FILE"] = writeAgentTestKey(t, dir, "command.pem", commandKey)
	if err := boot(env); err != nil {
		t.Fatalf("distinct keys: %v", err)
	}
	// A configured foreign key that cannot be read refuses boot.
	env["ELITEA_RUNTIME_SIGNING_KEY_FILE"] = filepath.Join(dir, "absent.pem")
	if err := boot(env); err == nil {
		t.Fatal("an unreadable command signing key booted")
	}
}

// secretVolume writes one key as the kubelet does for a Secret volume with
// defaultMode 0444: <dir>/<name> -> ..data/<name>, ..data -> ..<timestamp>/.
func secretVolume(t *testing.T, name string, key any) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stamp := filepath.Join(dir, "..2026_10_27_12_00_00.1")
	if err := os.Mkdir(stamp, 0o755); err != nil {
		t.Fatal(err)
	}
	path := writeAgentTestKey(t, stamp, name, key)
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(stamp), filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..data", name), filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, name)
}

// The chart mounts the egress token key and the agent assertion keys as
// whole-directory Secret volumes (defaultMode 0444, kubelet symlinks). Boot
// reads both: the egress key as the egress minter does, the ring's keys with
// ReadMountedKey.
func TestEliteaNativeBootsWithTheChartsSecretVolumes(t *testing.T) {
	revision := agentAssertionRevision(agentidentity.IdentityModeEliteaNative)
	agentKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, egressKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	agentFile := secretVolume(t, "es.pem", agentKey)
	env := map[string]string{
		"DEPLOYMENT_URL": "https://elitea.example.com",
		eliteanative.EnvConfig: fmt.Sprintf(`{"keys":[{"kid":"agent-es-1","alg":"ES256","file":%q}],
			"relying_parties":[{"id":"aws","audience":"sts.amazonaws.com","claims_profile":"aws"}]}`, agentFile),
		"ELITEA_EGRESS_TOKEN_SIGNING_KEY_FILE": secretVolume(t, "signing.pem", egressKey),
	}
	boot := func() (eliteaNativeAgentIdentity, error) {
		return eliteaNativeAgentIdentityAtBoot(context.Background(), profile.GovernedAdmission(revision), revision, lookupOf(env), nil, objectids.ProjectIDFromTestNumber(1), nil)
	}
	if got, err := boot(); err != nil || got.Provider == nil {
		t.Fatalf("boot over Secret volumes: %+v, %v", got, err)
	}
	// The egress key is still checked: the ring's own file named as the
	// egress key is refused (it is not an Ed25519 key, so the egress
	// reader refuses it first), and an unreadable egress key refuses boot.
	env["ELITEA_EGRESS_TOKEN_SIGNING_KEY_FILE"] = agentFile
	if _, err := boot(); err == nil {
		t.Fatal("the ring's key file as the egress token key booted")
	}
	env["ELITEA_EGRESS_TOKEN_SIGNING_KEY_FILE"] = filepath.Join(filepath.Dir(agentFile), "absent.pem")
	if _, err := boot(); err == nil {
		t.Fatal("an unreadable egress token key booted")
	}
}
