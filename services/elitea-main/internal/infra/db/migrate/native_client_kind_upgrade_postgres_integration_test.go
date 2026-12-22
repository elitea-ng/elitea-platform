package migrate_test

// Shared 0403 (issue 3811) against sign-ins in progress. A code exchange and a
// refresh each hold one row and then read the client. The upgrade must wait for
// them without holding what they read next: otherwise PostgreSQL ends one side
// as a deadlock, and it can be the person's sign-in.
// Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func TestNativeClientKindUpgradeDoesNotCrossASignInInProgress(t *testing.T) {
	const file = "0403_native_client_kind.sql"
	for name, held := range map[string]string{
		"a code exchange": `SELECT 1 FROM elitea_auth.native_authorizations FOR UPDATE`,
		"a refresh":       `SELECT 1 FROM elitea_auth.native_sessions FOR UPDATE`,
	} {
		t.Run(name, func(t *testing.T) {
			pool := newTokenAdminAccessDatabase(t)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			if _, err := pool.Exec(ctx, bootstrapschema.Initial); err != nil {
				t.Fatalf("apply the bootstrap schema: %v", err)
			}
			if err := migrate.New(pool, beforeFile{FS: platformmigrations.Files, first: file}).ApplyShared(ctx); err != nil {
				t.Fatalf("apply the corpus before %s: %v", file, err)
			}
			createPreviousReleaseNativeSession(t, pool, newUser(t, pool, "upgrade-lock@example.test"))

			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, held); err != nil {
				t.Fatal(err)
			}
			upgraded := make(chan error, 1)
			go func() { upgraded <- migrate.New(pool, platformmigrations.Files).ApplyShared(ctx) }()
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				var waiting bool
				if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks AS l JOIN pg_class AS c ON c.oid = l.relation
					WHERE NOT l.granted AND l.mode = 'AccessExclusiveLock' AND c.relname LIKE 'native\_%'
					  AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database()))`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("premise: the upgrade does not wait for the sign-in")
				}
			}
			if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '500ms'`); err != nil {
				t.Fatal(err)
			}
			var enabled bool
			if err := tx.QueryRow(ctx, `SELECT enabled FROM elitea_auth.native_clients LIMIT 1`).Scan(&enabled); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("the sign-in cannot read its client while the upgrade waits for it: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-upgraded; err != nil {
				t.Fatalf("the upgrade after the sign-in: %v", err)
			}
		})
	}
}
