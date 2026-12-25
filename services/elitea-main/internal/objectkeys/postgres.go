package objectkeys

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// DB is what the store needs from a pool.
type DB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type postgresTable struct{ db DB }

const selectKey = `
SELECT version, state = 'active', provider, root_key_id, wrapped_kek
  FROM elitea_storage.project_keys WHERE project_guid = $1 AND `

func (t postgresTable) active(ctx context.Context, project objectids.ProjectID) (row, error) {
	found, err := t.one(ctx, project, selectKey+`state = 'active'`, project)
	if !errors.Is(err, pgx.ErrNoRows) {
		return found, err
	}
	exists, hasKeys, err := t.project(ctx, project)
	switch {
	case err != nil:
		return row{}, err
	case !exists:
		return row{}, ErrProjectGone
	case hasKeys:
		return row{}, ErrNoActiveKey
	}
	return row{}, errNoKey
}

func (t postgresTable) version(ctx context.Context, ref objcrypt.KeyRef) (row, error) {
	found, err := t.one(ctx, ref.Project, selectKey+`version = $2`, ref.Project, int32(ref.Version))
	if !errors.Is(err, pgx.ErrNoRows) {
		return found, err
	}
	exists, _, err := t.project(ctx, ref.Project)
	switch {
	case err != nil:
		return row{}, err
	case !exists:
		return row{}, ErrProjectGone
	}
	return row{}, ErrUnknownVersion
}

func (t postgresTable) one(ctx context.Context, project objectids.ProjectID, sql string, args ...any) (row, error) {
	r := row{ref: objcrypt.KeyRef{Project: project}}
	var version int32
	err := t.db.QueryRow(ctx, sql, args...).Scan(&version, &r.active, &r.provider, &r.wrapped.RootKeyID, &r.wrapped.Ciphertext)
	if err != nil {
		return row{}, fmt.Errorf("objectkeys: read a project key: %w", err)
	}
	r.ref.Version = uint32(version) // the table holds 1 or more
	return r, nil
}

func (t postgresTable) project(ctx context.Context, project objectids.ProjectID) (exists, hasKeys bool, err error) {
	err = t.db.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1),
       EXISTS (SELECT 1 FROM elitea_storage.project_keys WHERE project_guid = $1)`, project).Scan(&exists, &hasKeys)
	if err != nil {
		return false, false, fmt.Errorf("objectkeys: read the project: %w", err)
	}
	return exists, hasKeys, nil
}

// createKey stores a key only for a project without one. The unique keys of the
// table settle two inserts at once, and the foreign key settles an insert against
// the delete of the project: PostgreSQL makes the later one wait for the earlier.
const createKey = `
INSERT INTO elitea_storage.project_keys (project_guid, version, state, provider, root_key_id, wrapped_kek)
SELECT $1, $2, 'active', $3, $4, $5
 WHERE NOT EXISTS (SELECT 1 FROM elitea_storage.project_keys WHERE project_guid = $1)
ON CONFLICT DO NOTHING`

func (t postgresTable) create(ctx context.Context, first row) error {
	_, err := t.db.Exec(ctx, createKey, first.ref.Project, int32(first.ref.Version), first.provider,
		first.wrapped.RootKeyID, first.wrapped.Ciphertext)
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.Code == "23503" { // foreign_key_violation
		return ErrProjectGone
	}
	if err != nil {
		return fmt.Errorf("objectkeys: store a project key: %w", err)
	}
	return nil
}
