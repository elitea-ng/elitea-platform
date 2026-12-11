package vaultring

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
)

func encodedKey(seed string) string {
	return base64.URLEncoding.EncodeToString([]byte(strings.Repeat(seed, 32)[:32]))
}

func lookupOf(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

// writeFile writes data with mode in a directory nobody else may write, as
// both file readers require.
func writeFile(t *testing.T, name, data string, mode os.FileMode) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func ringFile(t *testing.T, active string, keys map[string]string) string {
	t.Helper()
	parts := make([]string, 0, len(keys))
	for kid, key := range keys {
		parts = append(parts, fmt.Sprintf("%q:%q", kid, key))
	}
	return writeFile(t, "keyring.json", fmt.Sprintf(`{"active":%q,"keys":{%s}}`, active, strings.Join(parts, ",")), 0o400)
}

func assertNoKey(t *testing.T, err error, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if strings.Contains(err.Error(), key) {
			t.Fatalf("error carries key material: %v", err)
		}
	}
}

func TestFromEnvWithNoSourceIsNoRing(t *testing.T) {
	t.Parallel()
	loaded, err := FromEnv(context.Background(), lookupOf(nil))
	if err != nil || loaded.Ring != nil || loaded.Source != SourceNone {
		t.Fatalf("FromEnv(empty) = %+v, %v", loaded, err)
	}
}

// The fallback: SECRETS_MASTER_KEY becomes the one-key ring {legacy}, and
// start-up warns that the key is in the environment.
func TestFromEnvReadsTheEnvironmentKeyAsTheLegacyKid(t *testing.T) {
	t.Parallel()
	a := encodedKey("A")
	loaded, err := FromEnv(context.Background(), lookupOf(map[string]string{MasterKeyEnvVar: a}))
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Source != SourceEnv || loaded.Ring.Active() != vaultkey.LegacyKeyID || !loaded.Ring.HoldsKey(vaultkey.LegacyKeyID, []byte(a)) {
		t.Fatalf("FromEnv(env) = %s from %s", loaded.Ring, loaded.Source)
	}
	if len(loaded.Warnings) != 1 || !strings.Contains(loaded.Warnings[0], vaultkey.FileEnvVar) {
		t.Fatalf("warnings = %q; want one naming the key-ring file", loaded.Warnings)
	}
	// A trailing newline from a copied file keeps working (#412).
	loaded, err = FromEnv(context.Background(), lookupOf(map[string]string{MasterKeyEnvVar: a + "\n"}))
	if err != nil || !loaded.Ring.HoldsKey(vaultkey.LegacyKeyID, []byte(a)) {
		t.Fatalf("FromEnv(env with newline) = %v", err)
	}
}

func TestFromEnvReadsTheKeyRingFile(t *testing.T) {
	t.Parallel()
	a, b := encodedKey("A"), encodedKey("B")
	path := ringFile(t, vaultkey.LegacyKeyID, map[string]string{vaultkey.LegacyKeyID: a, "k2026": b})
	loaded, err := FromEnv(context.Background(), lookupOf(map[string]string{vaultkey.FileEnvVar: path}))
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Source != SourceFile || strings.Join(loaded.Ring.KeyIDs(), ",") != "k2026,legacy" || len(loaded.Warnings) != 0 {
		t.Fatalf("FromEnv(file) = %s from %s, warnings %q", loaded.Ring, loaded.Source, loaded.Warnings)
	}
}

// The file wins; an environment key beside it must be the ring's legacy key,
// or start-up stops (owner decision 3 on #2956).
func TestFromEnvRefusesAnEnvironmentKeyThatDisagreesWithTheFile(t *testing.T) {
	t.Parallel()
	a, b := encodedKey("A"), encodedKey("B")
	path := ringFile(t, vaultkey.LegacyKeyID, map[string]string{vaultkey.LegacyKeyID: a})
	loaded, err := FromEnv(context.Background(), lookupOf(map[string]string{vaultkey.FileEnvVar: path, MasterKeyEnvVar: a}))
	if err != nil || loaded.Source != SourceFile {
		t.Fatalf("agreeing sources: %v", err)
	}
	if len(loaded.Warnings) != 1 || !strings.Contains(loaded.Warnings[0], "remove the variable") ||
		!strings.Contains(loaded.Warnings[0], "must") || strings.Contains(loaded.Warnings[0], "ignored") {
		t.Fatalf("warnings = %q; want the matches-and-remove warning", loaded.Warnings)
	}
	_, err = FromEnv(context.Background(), lookupOf(map[string]string{vaultkey.FileEnvVar: path, MasterKeyEnvVar: b}))
	if err == nil || !strings.Contains(err.Error(), MasterKeyEnvVar) || !strings.Contains(err.Error(), vaultkey.FileEnvVar) {
		t.Fatalf("disagreeing sources = %v; want a refusal naming both", err)
	}
	assertNoKey(t, err, a, b)
}

func TestFromEnvFoldsTheLegacyKeyFileIn(t *testing.T) {
	t.Parallel()
	a, b := encodedKey("A"), encodedKey("B")
	legacy := writeFile(t, "master.key", a, 0o600)
	loaded, err := FromEnv(context.Background(), lookupOf(map[string]string{LegacyFileEnvVar: legacy}))
	if err != nil || loaded.Source != SourceLegacyFile || !loaded.Ring.HoldsKey(vaultkey.LegacyKeyID, []byte(a)) {
		t.Fatalf("FromEnv(legacy file) = %+v, %v", loaded, err)
	}
	// Beside an agreeing environment key it is one source.
	if _, err := FromEnv(context.Background(), lookupOf(map[string]string{LegacyFileEnvVar: legacy, MasterKeyEnvVar: a})); err != nil {
		t.Fatalf("agreeing legacy file and env: %v", err)
	}
	// Two spellings of one key agree: only the unused trailing bits differ.
	spelling := a[:42] + string(rune(a[42]+1)) + "="
	if spelling == a {
		t.Fatal("fixture: the spellings are identical")
	}
	if _, err := FromEnv(context.Background(), lookupOf(map[string]string{LegacyFileEnvVar: legacy, MasterKeyEnvVar: spelling})); err != nil {
		t.Fatalf("two spellings of one key were refused: %v", err)
	}
	_, err = FromEnv(context.Background(), lookupOf(map[string]string{LegacyFileEnvVar: legacy, MasterKeyEnvVar: b}))
	if err == nil || !strings.Contains(err.Error(), "different keys") {
		t.Fatalf("disagreeing legacy file and env = %v", err)
	}
	ring := ringFile(t, vaultkey.LegacyKeyID, map[string]string{vaultkey.LegacyKeyID: b})
	_, err = FromEnv(context.Background(), lookupOf(map[string]string{vaultkey.FileEnvVar: ring, LegacyFileEnvVar: legacy}))
	if err == nil || !strings.Contains(err.Error(), LegacyFileEnvVar) {
		t.Fatalf("legacy file disagreeing with the ring = %v", err)
	}
	assertNoKey(t, err, a, b)
}

// Fail closed with a clear start-up error on every missing or malformed source.
func TestFromEnvFailsClosed(t *testing.T) {
	t.Parallel()
	a, b := encodedKey("A"), encodedKey("B")
	cases := []struct {
		name    string
		env     map[string]string
		message string
	}{
		{"missing ring file", map[string]string{vaultkey.FileEnvVar: filepath.Join(t.TempDir(), "keyring.json")}, "no such file"},
		{"malformed ring file", map[string]string{vaultkey.FileEnvVar: writeFile(t, "keyring.json", "not json", 0o400)}, "not a JSON object"},
		{"ring file writable by others", map[string]string{vaultkey.FileEnvVar: writeFile(t, "keyring.json", `{"active":"legacy","keys":{"legacy":"`+a+`"}}`, 0o446)}, "writable by group or others"},
		{"ring without legacy while the gateway is attached", map[string]string{vaultkey.FileEnvVar: ringFile(t, "k2026", map[string]string{"k2026": b})}, GatewayDetachedEnvVar},
		{"active other than legacy", map[string]string{vaultkey.FileEnvVar: ringFile(t, "k2026", map[string]string{vaultkey.LegacyKeyID: a, "k2026": b})}, GatewayDetachedEnvVar},
		{"malformed environment key", map[string]string{MasterKeyEnvVar: a + " "}, MasterKeyEnvVar},
		{"short environment key", map[string]string{MasterKeyEnvVar: a[:40]}, MasterKeyEnvVar},
		{"malformed environment key beside a valid file", map[string]string{
			vaultkey.FileEnvVar: ringFile(t, vaultkey.LegacyKeyID, map[string]string{vaultkey.LegacyKeyID: a}),
			MasterKeyEnvVar:     "not-a-key",
		}, MasterKeyEnvVar},
		{"relative legacy file", map[string]string{LegacyFileEnvVar: "master.key"}, LegacyFileEnvVar},
		{"group-readable legacy file", map[string]string{LegacyFileEnvVar: writeFile(t, "master.key", a, 0o640)}, LegacyFileEnvVar},
		{"invalid detached flag", map[string]string{GatewayDetachedEnvVar: "yes", MasterKeyEnvVar: a}, GatewayDetachedEnvVar},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			loaded, err := FromEnv(context.Background(), lookupOf(tc.env))
			if err == nil {
				t.Fatalf("FromEnv accepted %s: %s", tc.name, loaded.Ring)
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("error %q does not say %q", err, tc.message)
			}
			assertNoKey(t, err, a, b)
		})
	}
}

// The owner's escape hatch for after #2974: with the gateway detached the
// active kid may differ from legacy, and legacy must still be there.
func TestFromEnvAllowsAnotherActiveKidOnceTheGatewayIsDetached(t *testing.T) {
	t.Parallel()
	a, b := encodedKey("A"), encodedKey("B")
	path := ringFile(t, "k2026", map[string]string{vaultkey.LegacyKeyID: a, "k2026": b})
	loaded, err := FromEnv(context.Background(), lookupOf(map[string]string{vaultkey.FileEnvVar: path, GatewayDetachedEnvVar: "true"}))
	if err != nil || loaded.Ring.Active() != "k2026" {
		t.Fatalf("FromEnv(detached) = %+v, %v", loaded, err)
	}
}

// Issue 2957: once every store names its kid, a detached deployment may drop
// legacy from the ring after the census shows nothing under it.
func TestFromEnvAllowsARingWithoutLegacyOnceTheGatewayIsDetached(t *testing.T) {
	t.Parallel()
	b := encodedKey("B")
	path := ringFile(t, "k2026", map[string]string{"k2026": b})
	loaded, err := FromEnv(context.Background(), lookupOf(map[string]string{vaultkey.FileEnvVar: path, GatewayDetachedEnvVar: "true"}))
	if err != nil || loaded.Ring.Has(vaultkey.LegacyKeyID) {
		t.Fatalf("FromEnv(detached, no legacy) = %+v, %v", loaded, err)
	}
}

func TestCurrentIsComputedOncePerConfiguration(t *testing.T) {
	t.Parallel()
	a := encodedKey("C")
	env := map[string]string{MasterKeyEnvVar: a}
	first, err := Current(lookupOf(env))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Current(lookupOf(env))
	if err != nil || first.Ring != second.Ring {
		t.Fatal("the same configuration must give the same ring")
	}
	other, err := Current(lookupOf(map[string]string{MasterKeyEnvVar: encodedKey("D")}))
	if err != nil || other.Ring == first.Ring {
		t.Fatal("a different configuration must give its own ring")
	}
	_, err = Current(lookupOf(map[string]string{MasterKeyEnvVar: "bad"}))
	if err == nil {
		t.Fatal("a malformed key was accepted")
	}
	if _, again := Current(lookupOf(map[string]string{MasterKeyEnvVar: "bad"})); !errors.Is(again, err) && again.Error() != err.Error() {
		t.Fatal("the same malformed configuration must give the same refusal")
	}
}

// The published-key refusal must name a remedy that works for each gateway.
// The LLM gateway reads no project vault from #2974, but elitea-main keeps the
// active key id at legacy until ELITEA_VAULT_KEYRING_GATEWAY_DETACHED is true
// (checkRules), so `vault rotate` alone cannot replace the key: each message
// must name the re-wrap of the legacy key (an attached ring), the detach
// variable (the step before `vault rotate`), and a runbook slug that exists.
// elitea-main holds the only copies of the refusal: the gateway no longer
// parses SECRETS_MASTER_KEY (#2974).
func TestThePublishedKeyRemedyWorksWhileTheRingIsAttached(t *testing.T) {
	for _, rel := range []string{
		"vaultring.go",
		"../api/v2/secrets/handler.go",
	} {
		body, err := os.ReadFile(rel)
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		start := strings.Index(text, "published in the source repository and must be treated as known")
		if start < 0 {
			t.Fatalf("%s: the published-key refusal is gone", rel)
		}
		message := text[start:min(len(text), start+700)]
		if !strings.Contains(message, "rewrap-centry-vault.py --from-key-file --to-key-file") {
			t.Errorf("%s: the published-key refusal does not name the re-wrap of the legacy key", rel)
		}
		if !strings.Contains(message, "GatewayDetachedEnvVar") {
			t.Errorf("%s: the published-key refusal does not name the detach variable before `vault rotate`", rel)
		}
		if !strings.Contains(message, "/deployment/vault-key-rotation-runbook") {
			t.Errorf("%s: the published-key refusal does not cite the runbook", rel)
		}
	}
	if _, err := os.Stat("../../../../apps/elitea-docs/src/content/docs/deployment/vault-key-rotation-runbook.mdx"); err != nil {
		t.Errorf("the cited runbook page does not exist: %v", err)
	}
}
