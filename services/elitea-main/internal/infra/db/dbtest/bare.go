package dbtest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// NewBare is New without the people, the roles and the projects that a fresh
// install holds: every table is there, with its keys and its triggers, and the
// tables of auth_core, centry.project, centry.platform_config and every table
// that refers to them are empty. It is for a test that counts all the rows of
// such a table, or that seeds the roles itself.
func NewBare(t testing.TB) *Database {
	t.Helper()
	database := New(t)
	ctx, cancel := context.WithTimeout(context.Background(), convertedBuildDeadline)
	defer cancel()
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		// The tables of the audit refuse a removal by a trigger.
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
			return err
		}
		// A legacy installation has the group tables, a fresh one has not.
		var tables string
		if err := tx.QueryRow(ctx, `
SELECT string_agg(name, ', ') FROM unnest(ARRAY[
    'public.auth_core__user', 'public.auth_core__role', 'public.auth_core__group', 'public.auth_core__scope',
    'public.auth_core__project_role', 'centry.project', 'centry.platform_config']) AS name
WHERE to_regclass(name) IS NOT NULL`).Scan(&tables); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `TRUNCATE `+tables+` CASCADE`)
		return err
	})
	if err != nil {
		t.Fatalf("dbtest: empty the tables of people and projects: %v", err)
	}
	return database
}
