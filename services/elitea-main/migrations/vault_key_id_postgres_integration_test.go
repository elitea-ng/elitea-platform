package migrations_test

// shared/0367 adds centry.secrets_key.key_id (issue 2956): the vault master
// key id that wrapped each project key, NULL meaning the kid legacy.
//
// The upgrade promise is that nothing has to be re-wrapped to start: every
// row stored before 0367 keeps decrypting, with the same SECRETS_MASTER_KEY
// and with a key-ring file whose legacy kid holds that key. The test builds
// the release before (the bootstrap schema without the column and the corpus
// without 0367), stores rows the way that release stored them (a row the
// legacy Python engine wrote, and one in the shape elitea-main's handler wrote,
// both without a kid), upgrades with the production runner, and reads every
// row back through the production readers.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/idforms"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const vaultKeyIDMigration = "0367_vault_key_id.sql"

// Static, so it runs without a database: a catalogue change only.
func TestVaultKeyIDMigrationIsANullableColumnWithNoBackfill(t *testing.T) {
	body, err := os.ReadFile("shared/" + vaultKeyIDMigration)
	if err != nil {
		t.Fatalf("read %s: %v", vaultKeyIDMigration, err)
	}
	sql := stripSQLComments(string(body))
	if !regexp.MustCompile(`(?i)\bADD\s+COLUMN\s+IF\s+NOT\s+EXISTS\s+key_id\s+text\s*;`).MatchString(sql) {
		t.Fatal("0367 no longer adds centry.secrets_key.key_id as a plain nullable text column")
	}
	if regexp.MustCompile(`(?i)\b(UPDATE|CREATE\s+(UNIQUE\s+)?INDEX|NOT\s+NULL|DEFAULT|CHECK)\b`).MatchString(sql) {
		t.Fatal("0367 backfills, indexes or constrains key_id; NULL must stay the kid legacy with no rewrite of any row")
	}
	if !strings.Contains(sql, "to_regclass('centry.secrets_key')") {
		t.Fatal("0367 is no longer guarded on centry.secrets_key")
	}
}

type pythonVaultFixture struct {
	KeyRowWrapped string `json:"secrets_key_row_wrapped"`
	DataRow       string `json:"secrets_data_row"`
	MasterKey     string `json:"master_key_env_value"`
	Plaintext     string `json:"vault_plaintext"`
}

func loadPythonVaultFixture(t *testing.T) pythonVaultFixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "centry", "vault-key-format.json"))
	if err != nil {
		t.Fatalf("read the centry vault fixture: %v", err)
	}
	var fixture pythonVaultFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse the centry vault fixture: %v", err)
	}
	return fixture
}

func TestVaultRowsStoredBeforeTheKeyRingStillDecryptAfterTheUpgrade(t *testing.T) {
	fixture := loadPythonVaultFixture(t)
	pool := newEmptyDatabase(t)
	applyBootstrapSchema(t, pool)
	// The release before had no key_id column at all; the bootstrap schema
	// declares it now, so take it away to stand in that release's shape.
	execSQL(t, pool, `ALTER TABLE centry.secrets_key DROP COLUMN key_id`)
	ctx, cancel := testContext()
	defer cancel()
	if err := migrate.New(pool, withoutFile{FS: migrations.Files, hidden: vaultKeyIDMigration}).ApplyShared(ctx); err != nil {
		t.Fatalf("apply the shared corpus before 0367: %v", err)
	}

	// The rows of the vault are named by the GUID of the project.
	vaultRow7 := idforms.ProjectVaultRowID(objectids.ProjectIDFromTestNumber(7).String())
	vaultRow8 := idforms.ProjectVaultRowID(objectids.ProjectIDFromTestNumber(8).String())

	// A row the legacy Python engine wrote, and a row in the handler's
	// pre-ring shape: a project key wrapped under SECRETS_MASTER_KEY, no kid.
	ring, err := vaultkey.Single(vaultkey.LegacyKeyID, []byte(fixture.MasterKey))
	if err != nil {
		t.Fatal(err)
	}
	defer ring.Destroy()
	reEncrypted, err := centrysecrets.RewriteWithRing(ring, nil, []byte(fixture.KeyRowWrapped), []byte(fixture.DataRow),
		[]centrysecrets.Mutation{{Collection: centrysecrets.RegularSecrets, Name: "handler_written", Value: "go-canary"}})
	if err != nil {
		t.Fatalf("write the handler-shape vault: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.secrets_key (id, data) VALUES ($2, $1), ($3, $1);
`, []byte(fixture.KeyRowWrapped), vaultRow7, vaultRow8); err != nil {
		t.Fatalf("store the pre-upgrade key rows: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO centry.secrets_data (id, data) VALUES ($3, $1), ($4, $2)`,
		[]byte(fixture.DataRow), reEncrypted, vaultRow7, vaultRow8); err != nil {
		t.Fatalf("store the pre-upgrade data rows: %v", err)
	}

	// The upgrade, with the production runner.
	if err := migrate.New(pool, migrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("upgrade the shared corpus: %v", err)
	}
	var nullKids int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.secrets_key WHERE key_id IS NULL`).Scan(&nullKids); err != nil {
		t.Fatalf("read the key ids after the upgrade: %v", err)
	}
	if nullKids != 2 {
		t.Fatalf("%d rows have a NULL key_id after the upgrade; want both: no row is rewritten", nullKids)
	}

	// Both start-up shapes an operator can have after the upgrade read every
	// row: the variable as before, and the key moved into a ring file as the
	// legacy kid.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ringPath := filepath.Join(dir, "keyring.json")
	if err := os.WriteFile(ringPath, []byte(`{"active":"legacy","keys":{"legacy":"`+fixture.MasterKey+`"}}`), 0o400); err != nil {
		t.Fatal(err)
	}
	for name, env := range map[string]map[string]string{
		"SECRETS_MASTER_KEY":           {vaultring.MasterKeyEnvVar: fixture.MasterKey},
		"ELITEA_VAULT_KEYRING_FILE":    {vaultkey.FileEnvVar: ringPath},
		"both, agreeing (the rollout)": {vaultkey.FileEnvVar: ringPath, vaultring.MasterKeyEnvVar: fixture.MasterKey},
	} {
		t.Run(name, func(t *testing.T) {
			loaded, err := vaultring.FromEnv(context.Background(), func(key string) (string, bool) {
				value, ok := env[key]
				return value, ok
			})
			if err != nil {
				t.Fatalf("compose the ring: %v", err)
			}
			defer loaded.Ring.Destroy()
			loader, err := storage.NewPostgresSecretVaultLoader(pool, loaded.Ring)
			if err != nil {
				t.Fatal(err)
			}
			defer loader.Destroy()
			python, err := loader.LoadProjectVault(ctx, objectids.ProjectIDFromTestNumber(7))
			if err != nil {
				t.Fatalf("the Python-written vault no longer opens: %v", err)
			}
			if !strings.Contains(fixture.Plaintext, "secrets") {
				t.Fatal("fixture: the plaintext is not a vault")
			}
			var plaintext struct {
				Secrets map[string]string `json:"secrets"`
			}
			if err := json.Unmarshal([]byte(fixture.Plaintext), &plaintext); err != nil {
				t.Fatal(err)
			}
			for secretName, value := range plaintext.Secrets {
				got, err := python.Lookup(secretName)
				if err != nil || got.Value != value {
					t.Fatalf("Python-written %s = %v; want the stored value", secretName, err)
				}
			}
			goWritten, err := loader.LoadProjectVault(ctx, objectids.ProjectIDFromTestNumber(8))
			if err != nil {
				t.Fatalf("the handler-shape vault no longer opens: %v", err)
			}
			if got, err := goWritten.Lookup("handler_written"); err != nil || got.Value != "go-canary" {
				t.Fatalf("handler-shape secret = %v", err)
			}
		})
	}
}
