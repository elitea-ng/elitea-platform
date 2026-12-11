package migrations_test

// shared/0383: elitea_runtime.security_signal_project_content, the
// per-project excerpt switch of the security signal export (ADR-0058
// E7.2a, issue 2430).
//
// The corpus has already run 0383; running the real file again proves it is
// idempotent and keeps the rows. Requires a PostgreSQL service
// (ELITEA_TEST_DATABASE_URL).

import (
	"os"
	"testing"
)

const projectContentMigration = "shared/0383_security_signal_project_content.sql"

func TestSecuritySignalProjectContentTable(t *testing.T) {
	pool := newMigratedPool(t)
	ctx, cancel := testContext()
	defer cancel()

	// The columns and their defaults: a new row is off.
	if _, err := pool.Exec(ctx, `INSERT INTO elitea_runtime.security_signal_project_content (project_id) VALUES (7)`); err != nil {
		t.Fatalf("insert a row: %v", err)
	}
	var enabled bool
	var author *int64
	if err := pool.QueryRow(ctx, `SELECT excerpt_enabled, updated_by FROM elitea_runtime.security_signal_project_content WHERE project_id = 7`).Scan(&enabled, &author); err != nil {
		t.Fatal(err)
	}
	if enabled || author != nil {
		t.Fatalf("a new row: excerpt_enabled %v, updated_by %v; want off and no author", enabled, author)
	}
	// One row per project; the checks refuse a project and an author that
	// are not positive.
	for name, statement := range map[string]string{
		"a second row":       `INSERT INTO elitea_runtime.security_signal_project_content (project_id) VALUES (7)`,
		"project 0":          `INSERT INTO elitea_runtime.security_signal_project_content (project_id) VALUES (0)`,
		"author 0":           `INSERT INTO elitea_runtime.security_signal_project_content (project_id, updated_by) VALUES (8, 0)`,
		"no excerpt_enabled": `INSERT INTO elitea_runtime.security_signal_project_content (project_id, excerpt_enabled) VALUES (9, NULL)`,
	} {
		if _, err := pool.Exec(ctx, statement); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_project_content SET excerpt_enabled = true, updated_by = 41 WHERE project_id = 7`); err != nil {
		t.Fatal(err)
	}

	// Idempotent: the file runs again and the row is kept.
	body, err := os.ReadFile(projectContentMigration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("re-run %s: %v", projectContentMigration, err)
	}
	if err := pool.QueryRow(ctx, `SELECT excerpt_enabled FROM elitea_runtime.security_signal_project_content WHERE project_id = 7`).Scan(&enabled); err != nil || !enabled {
		t.Fatalf("after a re-run: %v %v", enabled, err)
	}
}
