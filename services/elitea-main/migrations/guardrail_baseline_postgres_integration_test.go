package migrations_test

// shared/0318 (ADR-0058 E1.12, issue 2353): the baseline guardrail rows of
// a new install. Four databases, of which only the first inserts:
//
//   - empty: the bootstrap seed only (the untouched account 1);
//   - one real user;
//   - one guardrail row already;
//   - the bootstrap account that has signed in.
//
// The corpus applies 0318 once (the first case). For the others the rows
// are removed, the database is put in the state, and the file is applied
// again by hand: it must insert nothing.

import (
	"context"
	"io/fs"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

var baselineRowNames = []string{"baseline-prompt-injection", "baseline-secrets-input", "baseline-secrets-output"}

// baselineMigration is the file name of the baseline row migration, found by
// its suffix so a renumbering keeps this test.
func baselineMigration(t *testing.T) string {
	t.Helper()
	matches, err := fs.Glob(migrations.Files, "shared/*_guardrail_baseline_row.sql")
	if err != nil || len(matches) != 1 {
		t.Fatalf("baseline migration: %v %v", matches, err)
	}
	return matches[0]
}

func guardrailRowNames(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT name FROM gateway.governance_config WHERE type = 'guardrail' AND enabled ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func TestGuardrailBaselineRowsOnAFreshInstallOnly(t *testing.T) {
	pool := newMigratedPool(t)
	ctx, cancel := testContext()
	defer cancel()
	name := baselineMigration(t)

	// Empty: the corpus inserted the three rows.
	if got := guardrailRowNames(t, pool); !slices.Equal(got, baselineRowNames) {
		t.Fatalf("fresh install: guardrail rows %q, want %q", got, baselineRowNames)
	}
	var actionFlag bool
	if err := pool.QueryRow(ctx, `SELECT bool_and(d->>'action' = 'flag') FROM gateway.governance_config,
		jsonb_array_elements(data->'guardrail'->'detectors') AS d WHERE name LIKE 'baseline-%'`).Scan(&actionFlag); err != nil || !actionFlag {
		t.Fatalf("every baseline detector flags: %v %v", actionFlag, err)
	}

	reset := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM gateway.governance_config WHERE type = 'guardrail'`); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		state string
		setup string
		undo  string
		keep  []string
	}{
		{"one real user",
			`INSERT INTO public.auth_core__user (id, email, name) VALUES (2, 'person@example.com', 'Person')`,
			`DELETE FROM public.auth_core__user WHERE id = 2`, nil},
		{"one guardrail row",
			`INSERT INTO gateway.governance_config (type, section, name, data, enabled) VALUES ('guardrail', 'governance', 'own-row',
			 '{"guardrail": {"stage": "input", "detectors": [{"type": "secrets", "action": "block"}]}}'::jsonb, true)`,
			`DELETE FROM gateway.governance_config WHERE name = 'own-row'`, []string{"own-row"}},
		{"the bootstrap account signed in",
			`UPDATE public.auth_core__user SET last_login = (now() AT TIME ZONE 'UTC') WHERE id = 1`,
			`UPDATE public.auth_core__user SET last_login = NULL WHERE id = 1`, nil},
	} {
		reset()
		if _, err := pool.Exec(ctx, c.setup); err != nil {
			t.Fatalf("%s: %v", c.state, err)
		}
		execMigrationFile(t, pool, name)
		if got := guardrailRowNames(t, pool); !slices.Equal(got, c.keep) {
			t.Fatalf("%s: guardrail rows %q, want %q (nothing inserted)", c.state, got, c.keep)
		}
		if _, err := pool.Exec(ctx, c.undo); err != nil {
			t.Fatalf("%s undo: %v", c.state, err)
		}
	}

	// Back to the untouched seed with no row: the file inserts again, and a
	// second run inserts nothing more (idempotent).
	reset()
	execMigrationFile(t, pool, name)
	execMigrationFile(t, pool, name)
	if got := guardrailRowNames(t, pool); !slices.Equal(got, baselineRowNames) {
		t.Fatalf("re-applied on the seed: %q", got)
	}
}
