package guidswitch

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// legacyVersionDetails is the query of the definition of a version under the
// numbers. The server no longer reads that database (its reader takes GUIDs),
// and the digests of bindings and releases were computed over exactly this text.
//
//go:embed legacy_version_details.sql
var legacyVersionDetails string

// Beginner is what a pool gives to open a read-only transaction.
type Beginner interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// LegacyVersionReader is DigestReaders.Old: it reads the definition of a version
// from the project schema p_<number> of a database that is not converted. found
// is false when the project has no schema or the version is not in it (or
// belongs to another application).
func LegacyVersionReader(db Beginner) func(ctx context.Context, project, application, version int64) ([]byte, bool, error) {
	return func(ctx context.Context, project, application, version int64) ([]byte, bool, error) {
		schema, err := tenantschema.LegacyNameInt(project)
		if err != nil {
			return nil, false, nil
		}
		tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
		if err != nil {
			return nil, false, fmt.Errorf("guidswitch: read a version: %w", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT to_regnamespace($1) IS NOT NULL`, schema).Scan(&exists); err != nil {
			return nil, false, fmt.Errorf("guidswitch: read a version: %w", err)
		}
		if !exists {
			return nil, false, nil
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('search_path', $1 || ', public', true)`, pgx.Identifier{schema}.Sanitize()); err != nil {
			return nil, false, fmt.Errorf("guidswitch: read a version: %w", err)
		}
		var id, owner int64
		var details string
		err = tx.QueryRow(ctx, legacyVersionDetails, version, application).Scan(&id, &owner, &details)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("guidswitch: read the version %d of the project %d: %w", version, project, err)
		}
		if id != version || owner != application {
			return nil, false, nil
		}
		if !json.Valid([]byte(details)) {
			return nil, false, nil
		}
		return []byte(details), true, nil
	}
}
