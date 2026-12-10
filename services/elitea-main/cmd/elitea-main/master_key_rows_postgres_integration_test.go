package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpoauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// TestRefuseUnwrappedVaultKeys proves the start-up check that follows the
// master-key gate: with a key set, a stored project key that is still in the
// clear (32 raw or 44 encoded bytes) stops the start with the rewrap step
// named, while wrapped rows, an empty table and a database without the table
// all pass.
func TestRefuseUnwrappedVaultKeys(t *testing.T) {
	pool := newAdminUIEmailsPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := refuseUnwrappedVaultKeys(ctx, pool); err != nil {
		t.Fatalf("no centry.secrets_key table: error = %v, want nil", err)
	}
	if _, err := pool.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS centry;
		CREATE TABLE centry.secrets_key (id text PRIMARY KEY, data bytea NOT NULL, key_id TEXT)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if err := refuseUnwrappedVaultKeys(ctx, pool); err != nil {
		t.Fatalf("empty table: error = %v, want nil", err)
	}
	// A Fernet token over a 44-byte key is 140 characters.
	wrapped := append([]byte("gAAAAA"), bytes.Repeat([]byte("x"), 134)...)
	if _, err := pool.Exec(ctx, `INSERT INTO centry.secrets_key VALUES ('wrapped', $1)`, wrapped); err != nil {
		t.Fatalf("insert wrapped: %v", err)
	}
	if err := refuseUnwrappedVaultKeys(ctx, pool); err != nil {
		t.Fatalf("wrapped rows only: error = %v, want nil", err)
	}

	for _, size := range []int{32, 44} {
		if _, err := pool.Exec(ctx, `INSERT INTO centry.secrets_key VALUES ('clear', $1)
			ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data`, bytes.Repeat([]byte("k"), size)); err != nil {
			t.Fatalf("insert unwrapped: %v", err)
		}
		err := refuseUnwrappedVaultKeys(ctx, pool)
		if err == nil {
			t.Fatalf("%d-byte unwrapped key: error = nil, want a refusal", size)
		}
		for _, want := range []string{"rewrap-centry-vault.py", "SECRETS_MASTER_KEY"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%d-byte unwrapped key: error %q does not name %q", size, err, want)
			}
		}
		if strings.Contains(err.Error(), "kkkk") {
			t.Errorf("error leaks stored key bytes: %q", err)
		}
	}
}

// TestRefuseUnknownVaultKeyIDs proves the start-up check of stored kids
// (issue 2956): rows on kids the ring holds, and rows with no kid (the kid
// legacy), pass; a row on a kid the ring does not hold stops the start with
// that kid named and no key material in the message. A database without the
// column (migrations pending) passes.
func TestRefuseUnknownVaultKeyIDs(t *testing.T) {
	pool := newAdminUIEmailsPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	legacyKey := strings.Repeat("L", 43) + "="
	ring, err := vaultkey.New(vaultkey.LegacyKeyID, map[string][]byte{
		vaultkey.LegacyKeyID: []byte(legacyKey),
		"k2026":              []byte(strings.Repeat("K", 43) + "="),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ring.Destroy()

	if err := refuseUnknownVaultKeyIDs(ctx, pool, ring); err != nil {
		t.Fatalf("no table: error = %v, want nil", err)
	}
	if _, err := pool.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS centry;
		CREATE TABLE centry.secrets_key (id text PRIMARY KEY, data bytea NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	// Every vault reader selects key_id, so a table without it (0367 not
	// applied) must stop start-up, naming the migration.
	if err := refuseUnknownVaultKeyIDs(ctx, pool, ring); !errors.Is(err, errVaultKeyIDColumnMissing) ||
		!strings.Contains(err.Error(), "0367_vault_key_id.sql") || !strings.Contains(err.Error(), "elitea-migrate") {
		t.Fatalf("no key_id column: error = %v, want the schema-behind refusal", err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE centry.secrets_key ADD COLUMN key_id text;
		INSERT INTO centry.secrets_key VALUES ('a', 'x', NULL), ('b', 'x', 'legacy'), ('c', 'x', 'k2026')`); err != nil {
		t.Fatal(err)
	}
	if err := refuseUnknownVaultKeyIDs(ctx, pool, ring); err != nil {
		t.Fatalf("known kids only: error = %v, want nil", err)
	}
	if err := refuseUnknownVaultKeyIDs(ctx, pool, nil); err != nil {
		t.Fatalf("no ring (the development opt-out): error = %v, want nil", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO centry.secrets_key VALUES ('d', 'x', 'retired-2025')`); err != nil {
		t.Fatal(err)
	}
	err = refuseUnknownVaultKeyIDs(ctx, pool, ring)
	if !errors.Is(err, vaultkey.ErrUnknownKeyID) || !strings.Contains(err.Error(), "retired-2025") {
		t.Fatalf("unknown kid: error = %v, want ErrUnknownKeyID naming retired-2025", err)
	}
	if strings.Contains(err.Error(), legacyKey) || strings.Contains(err.Error(), "KKKK") {
		t.Fatalf("error leaks key material: %v", err)
	}
}

// TestRefuseRetiredSealKeyIDs proves the start-up check of the sealed stores
// (issue 2957): a ring may drop legacy once no row names it, and a live
// sealed row on a key id the ring does not hold stops the start with the key
// id and the store named. A database without the stores passes.
func TestRefuseRetiredSealKeyIDs(t *testing.T) {
	pool := newAdminUIEmailsPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	onlyB := vaultsealtest.Keys("b", map[string][]byte{"b": vaultsealtest.Raw(2)})
	if err := refuseRetiredSealKeyIDs(ctx, pool, onlyB); err != nil {
		t.Fatalf("no stores: error = %v, want nil", err)
	}
	if _, err := pool.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS elitea_auth;
		CREATE TABLE elitea_auth.mcp_oauth_tokens (id text PRIMARY KEY, project_id int, actor_id int, toolkit_id bigint,
		  resource text, revision bigint, encrypted_token bytea, expires_at timestamptz, revoked_at timestamptz)`); err != nil {
		t.Fatal(err)
	}
	sealed, err := vaultseal.New(onlyB, mcpoauth.TokensKeyLabel)
	if err != nil {
		t.Fatal(err)
	}
	insert := func(id string, envelope []byte, live bool) {
		t.Helper()
		expires := "now() + interval '1 hour'"
		if !live {
			expires = "now() - interval '1 hour'"
		}
		if _, err := pool.Exec(ctx, `INSERT INTO elitea_auth.mcp_oauth_tokens VALUES ($1, 1, 1, 1, 'r', 1, $2, `+expires+`, NULL)`,
			id, envelope); err != nil {
			t.Fatal(err)
		}
	}
	insert("on-b", sealed.Seal([]byte("x"), nil), true)
	// An expired grant is never read again, so its key id does not matter.
	insert("expired-legacy", vaultsealtest.LegacyEnvelope(vaultsealtest.Raw(1), mcpoauth.TokensKeyLabel, []byte("x"), nil), false)
	if err := refuseRetiredSealKeyIDs(ctx, pool, onlyB); err != nil {
		t.Fatalf("a ring without legacy and no live legacy row: error = %v, want nil", err)
	}
	insert("live-legacy", vaultsealtest.LegacyEnvelope(vaultsealtest.Raw(1), mcpoauth.TokensKeyLabel, []byte("x"), nil), true)
	err = refuseRetiredSealKeyIDs(ctx, pool, onlyB)
	if !errors.Is(err, vaultkey.ErrUnknownKeyID) || !strings.Contains(err.Error(), "legacy (mcp_oauth_tokens, 1 rows)") ||
		!strings.Contains(err.Error(), "vault rotate") {
		t.Fatalf("a live row on legacy: error = %v, want ErrUnknownKeyID naming legacy and the store", err)
	}
	withLegacy := vaultsealtest.Keys("b", map[string][]byte{vaultkey.LegacyKeyID: vaultsealtest.Raw(1), "b": vaultsealtest.Raw(2)})
	if err := refuseRetiredSealKeyIDs(ctx, pool, withLegacy); err != nil {
		t.Fatalf("legacy back in the ring: error = %v, want nil", err)
	}
}
