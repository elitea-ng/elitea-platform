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
// 2960) and shared 0375 (auth_core__token.purpose and
// centry.audit_events.credential_format, issue 2961) on a database whose
// auth_core__token a harness built by hand. Every PAT query reads those
// columns, so such a harness needs them. The harness runs the real files,
// not a copy of the columns, so it follows the migrations. Both files are
// guarded and idempotent.
func ApplyPATSecretHash(ctx context.Context, db Execer) error {
	for _, name := range []string{"0369_pat_secret_hash.sql", "0375_pat_purpose.sql"} {
		body, err := platformmigrations.Files.ReadFile("shared/" + name)
		if err != nil {
			return fmt.Errorf("dbtest: read %s: %w", name, err)
		}
		if _, err := db.Exec(ctx, string(body)); err != nil {
			return fmt.Errorf("dbtest: apply %s: %w", name, err)
		}
	}
	return nil
}
