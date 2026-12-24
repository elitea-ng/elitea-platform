package main

// Issue #3719 over a REAL Postgres database and a REAL project vault: the
// start-up seal moves the declared secret fields of ai_credentials rows into
// the vault, a second pass changes nothing, and a field the type does not
// declare stays where it is (and stays in the posture count). Skips with no
// ELITEA_TEST_DATABASE_URL, like every _postgres_integration_test.go here.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	sealTestSecret     = "sk-test-0123456789abcdefghijklmnopqrstuvwx"
	sealTestUndeclared = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	sealTestBootstrap  = "../../internal/infra/db/migrations/001_initial.sql"
)

const sealTestSeed = `
INSERT INTO centry.project (id, name, owner_id, create_success, suspended) VALUES (1, 'seal-test', 1, TRUE, FALSE), (2, 'seal-test-2', 1, TRUE, FALSE)
    ON CONFLICT (id) DO NOTHING;
SELECT create_tenant_schema('p_2');`

func newSealTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the PostgreSQL service-integration test")
	}
	bootstrap, err := os.ReadFile(sealTestBootstrap)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := dbtest.BuildContext(context.Background())
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer adminPool.Close()
	template, err := dbtest.EnsureTemplate(ctx, adminPool, dbtest.Spec{
		Files: platformmigrations.Files,
		Seed:  string(bootstrap) + sealTestSeed,
	})
	if err != nil {
		t.Fatalf("build the template: %v", err)
	}
	name := fmt.Sprintf("elitea_plaintext_seal_%d_%d", os.Getpid(), time.Now().UnixNano())
	if err := dbtest.CreateFromTemplate(ctx, adminPool, template, name); err != nil {
		t.Fatalf("create the database: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = name
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, stop := context.WithTimeout(context.Background(), 120*time.Second)
		defer stop()
		drop, err := pgxpool.New(dropCtx, databaseURL)
		if err != nil {
			return
		}
		defer drop.Close()
		_, _ = drop.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	return pool
}

func readSealTestRow(t *testing.T, pool *pgxpool.Pool, id int) map[string]any {
	t.Helper()
	var raw string
	if err := pool.QueryRow(context.Background(), `SELECT data::text FROM p_1.configuration WHERE id = $1`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

// vaultDigest fingerprints every vault row, so a second pass that wrote
// anything (even a rewrite of the same value) is seen.
func vaultDigest(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT id::text, data::text FROM centry.secrets_data ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	sum := sha256.New()
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(sum, "%s=%s;", id, data)
	}
	return fmt.Sprintf("%x", sum.Sum(nil))
}

var sealTestReference = regexp.MustCompile(`^\{\{secret\.[0-9a-f]{32}\}\}$`)

func TestStartupSealMovesDeclaredSecretsOnceAndLeavesTheRest(t *testing.T) {
	pool := newSealTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	insert := func(title, section string, data map[string]any) {
		encoded, _ := json.Marshal(data)
		if _, err := pool.Exec(ctx, `INSERT INTO p_1.configuration (project_id, elitea_title, type, section, data, created_at) VALUES (1, $1, 'open_ai', $2, $3::jsonb, now() AT TIME ZONE 'UTC')`,
			title, section, string(encoded)); err != nil {
			t.Fatal(err)
		}
	}
	// 1: a declared secret field in plain text, beside an undeclared credential field.
	insert("plain", plaintextProviderSection, map[string]any{
		"api_base": "https://api.openai.com/v1", "api_key": sealTestSecret, "custom_token": sealTestUndeclared})
	// 2: already a reference. 3: another section, which this pass never reads.
	insert("sealed", plaintextProviderSection, map[string]any{"api_key": "{{secret.00000000000000000000000000000001}}"})
	insert("other", "credentials", map[string]any{"api_key": sealTestSecret})

	env := func(name string) (string, bool) {
		if name == v2secrets.AllowUnwrappedEnvVar {
			return "true", true
		}
		return "", false
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	sealPlaintextCredentialsOnStart(ctx, pool, env, logger)

	first := readSealTestRow(t, pool, 1)
	reference, _ := first["api_key"].(string)
	if !sealTestReference.MatchString(reference) {
		t.Fatalf("api_key = %q, want a {{secret.NAME}} reference", reference)
	}
	if first["api_base"] != "https://api.openai.com/v1" {
		t.Fatalf("api_base changed: %v", first["api_base"])
	}
	if first["custom_token"] != sealTestUndeclared {
		t.Fatal("the undeclared credential field was moved or changed")
	}
	if got, err := v2secrets.NewHandler(pool).ResolveSecretValue(ctx, "1", reference); err != nil || got != sealTestSecret {
		t.Fatalf("the vault holds %q (%v), want the original value", got, err)
	}
	if data := readSealTestRow(t, pool, 2); data["api_key"] != "{{secret.00000000000000000000000000000001}}" {
		t.Fatalf("a reference was rewritten: %v", data["api_key"])
	}
	if data := readSealTestRow(t, pool, 3); data["api_key"] != sealTestSecret {
		t.Fatal("a row of another section was sealed")
	}

	// A second pass is a no-op: same rows, same vault bytes.
	rowsBefore := []map[string]any{readSealTestRow(t, pool, 1), readSealTestRow(t, pool, 2), readSealTestRow(t, pool, 3)}
	vaultBefore := vaultDigest(t, pool)
	sealPlaintextCredentialsOnStart(ctx, pool, env, logger)
	for i, before := range rowsBefore {
		after := readSealTestRow(t, pool, i+1)
		b, _ := json.Marshal(before)
		a, _ := json.Marshal(after)
		if string(a) != string(b) {
			t.Fatalf("row %d changed on the second pass:\n%s\n%s", i+1, b, a)
		}
	}
	if vaultDigest(t, pool) != vaultBefore {
		t.Fatal("the second pass wrote to the vault")
	}

	// The undeclared field keeps the row in the posture count; nothing else does.
	counts, err := plaintextPostureSource(pool)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 1 || counts[0].ProjectID != objectids.ProjectIDFromTestNumber(1) || counts[0].Rows != 1 {
		t.Fatalf("posture counts = %+v, want project 1 with the one row that has an undeclared field", counts)
	}

	// The switch off seals nothing.
	insert("late", plaintextProviderSection, map[string]any{"api_key": sealTestSecret})
	off := func(name string) (string, bool) {
		if name == sealPlaintextOnStartEnv {
			return "false", true
		}
		return env(name)
	}
	sealPlaintextCredentialsOnStart(ctx, pool, off, logger)
	if data := readSealTestRow(t, pool, 4); data["api_key"] != sealTestSecret {
		t.Fatal("the seal ran with ELITEA_SEAL_PLAINTEXT_CREDENTIALS_ON_START=false")
	}
}

// One row that cannot be sealed must not keep the rows after it, or the
// projects after it, from being sealed: the pass skips it, finishes, and the
// posture still counts it.
func TestStartupSealSkipsARowItCannotSealAndContinues(t *testing.T) {
	pool := newSealTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, statement := range []string{
		`CREATE FUNCTION p_1.refuse_poison() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				IF NEW.elitea_title = 'poison' THEN RAISE EXCEPTION 'refused'; END IF;
				RETURN NEW;
			END $$`,
		`CREATE TRIGGER refuse_poison BEFORE UPDATE ON p_1.configuration FOR EACH ROW EXECUTE FUNCTION p_1.refuse_poison()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(project int, title string) {
		encoded, _ := json.Marshal(map[string]any{"api_key": sealTestSecret})
		if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO p_%d.configuration (project_id, elitea_title, type, section, data, created_at)
			VALUES ($1, $2, 'open_ai', 'ai_credentials', $3::jsonb, now() AT TIME ZONE 'UTC')`, project),
			project, title, string(encoded)); err != nil {
			t.Fatal(err)
		}
	}
	insert(1, "poison")
	insert(1, "after")
	insert(2, "other-project")
	env := func(name string) (string, bool) {
		if name == v2secrets.AllowUnwrappedEnvVar {
			return "true", true
		}
		return "", false
	}
	sealPlaintextCredentialsOnStart(ctx, pool, env, slog.New(slog.NewTextHandler(io.Discard, nil)))

	if data := readSealTestRow(t, pool, 1); data["api_key"] != sealTestSecret {
		t.Fatal("the row that cannot be sealed was changed")
	}
	if data := readSealTestRow(t, pool, 2); !sealTestReference.MatchString(fmt.Sprint(data["api_key"])) {
		t.Fatalf("the row after the failing one was not sealed: %v", data["api_key"])
	}
	var raw string
	if err := pool.QueryRow(ctx, `SELECT data::text FROM p_2.configuration`).Scan(&raw); err != nil || !regexp.MustCompile(`\{\{secret\.[0-9a-f]{32}\}\}`).MatchString(raw) {
		t.Fatalf("the project after the failing one was not sealed: %s (%v)", raw, err)
	}
	counts, err := plaintextPostureSource(pool)(ctx)
	if err != nil || len(counts) != 1 || counts[0].ProjectID != objectids.ProjectIDFromTestNumber(1) || counts[0].Rows != 1 {
		t.Fatalf("posture counts = %+v, %v; want only the unsealed row of project 1", counts, err)
	}
}
