package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultrotation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// requireVaultMasterKey decides whether elitea-main may start with the vault
// key ring it was given. It reads the environment through the injected getenv
// and has no side effects, so the policy is testable without executing
// start-up.
//
// elitea-main always composes the secrets handler, which is the one writer of
// project vault keys, and every vault reader and writer takes the ring
// internal/vaultring composes: the mounted ELITEA_VAULT_KEYRING_FILE, or
// SECRETS_MASTER_KEY (or ELITEA_VAULT_MASTER_KEY_FILE) as the one-key ring
// {legacy}. The rules:
//
//   - a valid ring: start, nothing to report;
//   - a malformed key or ring, a missing or unreadable key-ring file, sources
//     that disagree, a ring without legacy, or an active kid other than
//     legacy while the LLM gateway still opens the vault: refuse, whatever
//     the opt-out says — a typo must never downgrade wrapped storage to
//     plaintext (#412);
//   - no key: refuse, unless v2secrets.AllowUnwrappedEnvVar is "true". That
//     opt-out is for a developer machine and returns a warning the caller logs;
//   - the opt-out next to OIDC_ISSUER_URL or ELITEA_AUTH_CONFIG_FILE: refuse,
//     with or without a key — that deployment is not a developer machine.
//
// No error here carries key material: vaultring reports only variable names,
// kids and the rule that failed.
func requireVaultMasterKey(getenv func(string) string) (warning string, err error) {
	// MasterKeyFromEnv first, so a malformed SECRETS_MASTER_KEY keeps the
	// exact message it always had (#412).
	if _, err := v2secrets.MasterKeyFromEnv(getenv); err != nil {
		return "", err
	}
	loaded, err := vaultring.FromEnv(context.Background(), func(name string) (string, bool) {
		value := getenv(name)
		return value, value != ""
	})
	if err != nil {
		return "", err
	}
	defer loaded.Ring.Destroy()
	optOut := false
	switch getenv(v2secrets.AllowUnwrappedEnvVar) {
	case "", "false":
	case "true":
		optOut = true
	default:
		return "", fmt.Errorf("%s must be true or false", v2secrets.AllowUnwrappedEnvVar)
	}
	// The opt-out is for a developer machine. A deployment with a real
	// authentication configuration is not one, whatever else it holds, so the
	// opt-out is refused there even when a key is also set (#2958; the same
	// rule developmentFlagsFromEnv applies to the legacy-schema bootstrap).
	if optOut {
		for _, configured := range []string{"OIDC_ISSUER_URL", "ELITEA_AUTH_CONFIG_FILE"} {
			if getenv(configured) != "" {
				return "", fmt.Errorf("%s=true is a local-development opt-out and must not be set when %s is configured. "+
					"Supply %s (a base64url-encoded 32-byte Fernet key, the same value the LLM gateway uses) and remove %s",
					v2secrets.AllowUnwrappedEnvVar, configured, v2secrets.MasterKeyEnvVar, v2secrets.AllowUnwrappedEnvVar)
			}
		}
	}
	if loaded.Ring != nil {
		return "", nil
	}
	if !optOut {
		return "", fmt.Errorf("%s is required: elitea-main stores every project vault key wrapped with it "+
			"and refuses to store them in the clear. Supply a base64url-encoded 32-byte Fernet key "+
			"(the same value the LLM gateway uses), or mount a key-ring file and set %s. "+
			"For a throwaway local stack only, set %s=true to store the keys unwrapped",
			v2secrets.MasterKeyEnvVar, vaultkey.FileEnvVar, v2secrets.AllowUnwrappedEnvVar)
	}
	return fmt.Sprintf("%s=true and no %s: every project vault key is stored UNWRAPPED, "+
		"so anyone who can read the database can open every project secret. Development use only",
		v2secrets.AllowUnwrappedEnvVar, v2secrets.MasterKeyEnvVar), nil
}

// rowQuerier is the one pool method refuseUnwrappedVaultKeys needs.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// refuseUnwrappedVaultKeys runs at start-up when SECRETS_MASTER_KEY is set. A
// project key stored in the clear (the 32 raw or 44 encoded bytes a keyless
// deployment wrote) cannot be opened once a master key is set, so starting
// would turn every secret read into a failure. Refusing here names the one-time
// rewrap instead. A wrapped key is a Fernet token, far longer than 44 bytes.
// A database without the table (nothing stored yet) passes.
func refuseUnwrappedVaultKeys(ctx context.Context, pool rowQuerier) error {
	var unwrapped int64
	err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM centry.secrets_key WHERE length(data) IN (32, 44)`).Scan(&unwrapped)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000") {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check stored project vault keys: %w", err)
	}
	if unwrapped > 0 {
		return fmt.Errorf("%s is set but %d project vault key(s) are stored unwrapped and cannot be opened with it; "+
			"run deploy/scripts/rewrap-centry-vault.py --to-key-file <file holding that key> --apply against this database first "+
			"(on a copy, then for real), then start elitea-main", v2secrets.MasterKeyEnvVar, unwrapped)
	}
	return nil
}

// vaultKeyIDSample bounds the start-up check of stored kids. The check reads
// DISTINCT kids, so the bound is on kids, not rows: a database holds a
// handful.
const vaultKeyIDSample = 64

// refuseUnknownVaultKeyIDs runs at start-up beside refuseUnwrappedVaultKeys.
// A key row whose key_id the ring does not hold cannot be opened, so starting
// would turn every read of that project's secrets into a failure. Refusing
// here names the missing kid instead. A NULL key_id is the kid legacy, which
// the ring always holds (internal/vaultring). A database without the centry
// table or schema has no vault yet and passes. A database whose table lacks
// key_id (shared migration 0367 not applied) is refused: every vault read and
// write selects the column, so starting would turn each one into a 42703, and
// the migration head check runs only with the runtime plane on.
func refuseUnknownVaultKeyIDs(ctx context.Context, pool rowsQuerier, ring *vaultkey.Ring) error {
	if ring == nil {
		return nil
	}
	rows, err := pool.Query(ctx,
		`SELECT DISTINCT key_id FROM centry.secrets_key WHERE key_id IS NOT NULL ORDER BY key_id LIMIT $1`,
		vaultKeyIDSample)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000") {
		return nil
	}
	if errors.As(err, &pgErr) && pgErr.Code == "42703" {
		return errVaultKeyIDColumnMissing
	}
	if err != nil {
		return fmt.Errorf("check the key ids of stored project vault keys: %w", err)
	}
	defer rows.Close()
	var unknown []string
	for rows.Next() {
		var kid string
		if err := rows.Scan(&kid); err != nil {
			return fmt.Errorf("check the key ids of stored project vault keys: %w", err)
		}
		if !ring.Has(kid) {
			unknown = append(unknown, kid)
		}
	}
	if err := rows.Err(); err != nil {
		if errors.As(err, &pgErr) && pgErr.Code == "42703" {
			return errVaultKeyIDColumnMissing
		}
		return fmt.Errorf("check the key ids of stored project vault keys: %w", err)
	}
	if len(unknown) > 0 {
		return fmt.Errorf("%w: stored project vault keys were wrapped under key id(s) %s, which the vault key ring "+
			"(%s) does not hold; put those keys back in the ring before you start, "+
			"or every secret of those projects becomes unreadable",
			vaultkey.ErrUnknownKeyID, strings.Join(unknown, ", "), ring)
	}
	return nil
}

// errVaultKeyIDColumnMissing is the start-up refusal of a database older than
// this binary's vault readers.
var errVaultKeyIDColumnMissing = errors.New("the database schema is behind this binary: centry.secrets_key has no " +
	"key_id column (shared migration 0367_vault_key_id.sql); run elitea-migrate before you start elitea-main")

// rowsQuerier is the one pool method refuseUnknownVaultKeyIDs needs.
type rowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// refuseRetiredSealKeyIDs is refuseUnknownVaultKeyIDs for the stores sealed
// under a key derived from the vault master key (issue 2957): a live envelope
// whose key id the ring does not hold cannot be opened, so starting would
// turn every read of it into a failure. A ring that dropped legacy while rows
// still name it is the case this catches. A store whose table does not exist
// passes.
func refuseRetiredSealKeyIDs(ctx context.Context, pool vaultseal.DB, ring *vaultkey.Ring) error {
	if ring == nil {
		return nil
	}
	counts, err := vaultrotation.Census(ctx, pool)
	if err != nil {
		return fmt.Errorf("check the key ids of sealed credentials: %w", err)
	}
	var unknown []string
	for _, c := range counts {
		if c.Store != vaultrotation.ProjectKeysStore && c.Rows > 0 && !ring.Has(c.KeyID) {
			unknown = append(unknown, fmt.Sprintf("%s (%s, %d rows)", c.KeyID, c.Store, c.Rows))
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("%w: sealed credentials are still on key id(s) %s, which the vault key ring (%s) does not hold; "+
			"put those keys back in the ring and run `elitea-main vault rotate` before you remove them",
			vaultkey.ErrUnknownKeyID, strings.Join(unknown, ", "), ring)
	}
	return nil
}
