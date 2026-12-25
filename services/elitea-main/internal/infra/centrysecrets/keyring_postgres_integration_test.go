package centrysecrets_test

// The vault master key ring against a real PostgreSQL (issue 2956): a project
// key row written under kid A stays readable after the active kid becomes B
// while A stays in the ring, and once A is removed every reader and writer
// refuses the row with the typed unknown-kid error naming A. It runs the
// production writer (the secrets handler, the one minter of key rows) and the
// production readers (the storage loader, the current-vault repository) over
// a schema built by the bootstrap schema and the ledgered shared corpus.
//
// Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/idforms"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const keyringDatabaseEnv = "ELITEA_TEST_DATABASE_URL"

var keyringDatabaseSeq atomic.Uint64

func keyringKey(seed string) []byte {
	return []byte(base64.URLEncoding.EncodeToString([]byte(strings.Repeat(seed, 32)[:32])))
}

func keyringRing(t *testing.T, active string, kids ...string) *vaultkey.Ring {
	t.Helper()
	keys := map[string][]byte{}
	for _, kid := range kids {
		keys[kid] = keyringKey(strings.ToUpper(kid[:1]))
	}
	ring, err := vaultkey.New(active, keys)
	if err != nil {
		t.Fatalf("build the key ring: %v", err)
	}
	t.Cleanup(ring.Destroy)
	return ring
}

func newKeyringDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(keyringDatabaseEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the vault key ring PostgreSQL test", keyringDatabaseEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	name := fmt.Sprintf("elitea_keyring_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), keyringDatabaseSeq.Add(1))
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("create database: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", keyringDatabaseEnv, err)
	}
	config.ConnConfig.Database = name
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer dropCancel()
		dropPool, dropErr := pgxpool.New(dropCtx, databaseURL)
		if dropErr != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	if _, err := migrate.Bootstrap(ctx, pool, bootstrapschema.Initial); err != nil {
		t.Fatalf("apply the bootstrap schema: %v", err)
	}
	if err := migrate.New(pool, platformmigrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("apply the shared corpus: %v", err)
	}
	return pool
}

func storedKeyID(t *testing.T, pool *pgxpool.Pool, vaultID string) *string {
	t.Helper()
	var kid *string
	if err := pool.QueryRow(context.Background(),
		`SELECT key_id FROM centry.secrets_key WHERE id = $1`, vaultID).Scan(&kid); err != nil {
		t.Fatalf("read the key id of %s: %v", vaultID, err)
	}
	return kid
}

func TestKeyRingRowStaysReadableAcrossAnActiveKidChange(t *testing.T) {
	pool := newKeyringDatabase(t)
	ctx := context.Background()
	project := objectids.ProjectIDFromTestNumber(41)
	projectID := project.String()
	other := objectids.ProjectIDFromTestNumber(42)

	// 1. Kid a is active: the handler mints the project's vault and records a.
	ringA := keyringRing(t, "a", "a", "legacy")
	writerA := v2secrets.NewHandler(pool, v2secrets.WithVaultKeyRing(ringA))
	if err := writerA.StoreSecret(ctx, nil, projectID, "api_key", "value-under-a"); err != nil {
		t.Fatalf("store under kid a: %v", err)
	}
	if kid := storedKeyID(t, pool, idforms.ProjectVaultRowID(projectID)); kid == nil || *kid != "a" {
		t.Fatalf("the key row records %v; want the active kid a", kid)
	}

	// 2. The active kid becomes b, a stays in the ring: every reader still
	// opens the row written under a, and a write keeps the row's kid.
	ringAB := keyringRing(t, "b", "a", "b", "legacy")
	loader, err := storage.NewPostgresSecretVaultLoader(pool, ringAB)
	if err != nil {
		t.Fatal(err)
	}
	defer loader.Destroy()
	vault, err := loader.LoadProjectVault(ctx, project)
	if err != nil {
		t.Fatalf("load the vault written under a with b active: %v", err)
	}
	if secret, err := vault.Lookup("api_key"); err != nil || secret.Value != "value-under-a" {
		t.Fatalf("lookup = %v; want the value written under a", err)
	}
	writerB := v2secrets.NewHandler(pool, v2secrets.WithVaultKeyRing(ringAB))
	if value, err := writerB.LookupProjectSecret(ctx, projectID, "api_key"); err != nil || value != "value-under-a" {
		t.Fatalf("handler read with b active = %v", err)
	}
	repository, err := repos.NewCurrentSecretVaultRepository(pool, ringAB)
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Destroy()
	if err := repository.MutateProject(ctx, project, []centrysecrets.Mutation{
		{Collection: centrysecrets.HiddenSecrets, Name: "second", Value: "written-with-b-active"},
	}); err != nil {
		t.Fatalf("rewrite the vault with b active: %v", err)
	}
	if kid := storedKeyID(t, pool, idforms.ProjectVaultRowID(projectID)); kid == nil || *kid != "a" {
		t.Fatalf("a rewrite moved the key row to %v; the row's kid changes only with a re-wrap", kid)
	}
	// A vault minted now is wrapped under b.
	if err := writerB.StoreSecret(ctx, nil, other.String(), "fresh", "value-under-b"); err != nil {
		t.Fatalf("store under kid b: %v", err)
	}
	if kid := storedKeyID(t, pool, idforms.ProjectVaultRowID(other.String())); kid == nil || *kid != "b" {
		t.Fatalf("a new key row records %v; want the active kid b", kid)
	}

	// 3. Kid a is removed: every path refuses the row with the typed error
	// naming a, and the row is left as it is.
	ringB := keyringRing(t, "b", "b", "legacy")
	var before []byte
	if err := pool.QueryRow(ctx, `SELECT data FROM centry.secrets_data WHERE id = $1`, idforms.ProjectVaultRowID(projectID)).Scan(&before); err != nil {
		t.Fatal(err)
	}
	var keyRow []byte
	var keyID *string
	var dataRow []byte
	if err := pool.QueryRow(ctx, `
SELECT k.data, k.key_id, d.data FROM centry.secrets_key k JOIN centry.secrets_data d ON d.id = k.id
WHERE k.id = $1`, idforms.ProjectVaultRowID(projectID)).Scan(&keyRow, &keyID, &dataRow); err != nil {
		t.Fatal(err)
	}
	_, err = centrysecrets.OpenWithRing(ringB, keyID, keyRow, dataRow)
	assertUnknownKid(t, "centrysecrets.OpenWithRing", err, "a")

	writerOnlyB := v2secrets.NewHandler(pool, v2secrets.WithVaultKeyRing(ringB))
	_, err = writerOnlyB.LookupProjectSecret(ctx, projectID, "api_key")
	assertUnknownKid(t, "the secrets handler", err, "a")

	repositoryB, err := repos.NewCurrentSecretVaultRepository(pool, ringB)
	if err != nil {
		t.Fatal(err)
	}
	defer repositoryB.Destroy()
	err = repositoryB.MutateProject(ctx, project, []centrysecrets.Mutation{
		{Collection: centrysecrets.HiddenSecrets, Name: "third", Value: "never-written"},
	})
	assertUnknownKid(t, "the current-vault repository", err, "a")

	loaderB, err := storage.NewPostgresSecretVaultLoader(pool, ringB)
	if err != nil {
		t.Fatal(err)
	}
	defer loaderB.Destroy()
	if _, err := loaderB.LoadProjectVault(ctx, project); !errors.Is(err, storage.ErrContentUnavailable) || errors.Is(err, storage.ErrVaultAbsent) {
		t.Fatalf("loader with a removed = %v; want unavailable, never absent", err)
	}
	var after []byte
	if err := pool.QueryRow(ctx, `SELECT data FROM centry.secrets_data WHERE id = $1`, idforms.ProjectVaultRowID(projectID)).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("a refused write changed the vault")
	}
}

func assertUnknownKid(t *testing.T, path string, err error, kid string) {
	t.Helper()
	var unknown *vaultkey.UnknownKeyIDError
	if !errors.As(err, &unknown) || unknown.KeyID != kid {
		t.Fatalf("%s with kid %s removed = %v; want a *vaultkey.UnknownKeyIDError naming %s", path, kid, err, kid)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("%q", kid)) {
		t.Fatalf("%s: error %q does not name the kid", path, err)
	}
}
