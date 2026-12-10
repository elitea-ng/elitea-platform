package dbtest

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"

	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// Execer is a *pgxpool.Pool, a *pgx.Conn or a pgx.Tx.
type Execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// ApplyPATSecretHash runs shared 0369 (auth_core__token.secret_hash, issue
// 2960) on a database whose auth_core__token a harness built by hand. Every
// PAT query reads the column, so such a harness needs it. The harness runs
// the real file, not a copy of the column, so it follows the migration.
// The file is guarded and idempotent.
func ApplyPATSecretHash(ctx context.Context, db Execer) error {
	body, err := platformmigrations.Files.ReadFile("shared/0369_pat_secret_hash.sql")
	if err != nil {
		return fmt.Errorf("dbtest: read 0369: %w", err)
	}
	if _, err := db.Exec(ctx, string(body)); err != nil {
		return fmt.Errorf("dbtest: apply 0369: %w", err)
	}
	return nil
}
