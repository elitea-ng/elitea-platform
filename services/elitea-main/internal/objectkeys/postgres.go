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

// readKey answers everything about one key in one statement, so in one snapshot:
// the project, whether it has a key, and the key that match names. Two statements
// could see a key that another replica stored between them, and take it for a
// project whose keys are all retired. No row means no project.
func readKey(match string) string {
	return `
SELECT EXISTS (SELECT 1 FROM elitea_storage.project_keys WHERE project_guid = p.id),
       k.version, k.state = 'active', k.provider, k.root_key_id, k.wrapped_kek
  FROM centry.project AS p
  LEFT JOIN elitea_storage.project_keys AS k ON k.project_guid = p.id AND ` + match + `
 WHERE p.id = $1`
}

func (t postgresTable) active(ctx context.Context, project objectids.ProjectID) (row, error) {
	found, hasKeys, err := t.one(ctx, project, readKey(`k.state = 'active'`), project)
	switch {
	case err != nil:
		return row{}, err
	case found.ref.Version != 0:
		return found, nil
	case hasKeys:
		return row{}, ErrNoActiveKey
	}
	return row{}, errNoKey
}

func (t postgresTable) version(ctx context.Context, ref objcrypt.KeyRef) (row, error) {
	found, _, err := t.one(ctx, ref.Project, readKey(`k.version = $2`), ref.Project, int32(ref.Version))
	if err == nil && found.ref.Version == 0 {
		err = ErrUnknownVersion
	}
	return found, err
}

// one runs readKey. The version of the row is 0 when the key is not there.
func (t postgresTable) one(ctx context.Context, project objectids.ProjectID, sql string, args ...any) (found row, hasKeys bool, err error) {
	var (
		version         *int32
		active          *bool
		provider, keyID *string
		envelope        []byte
	)
	err = t.db.QueryRow(ctx, sql, args...).Scan(&hasKeys, &version, &active, &provider, &keyID, &envelope)
	if errors.Is(err, pgx.ErrNoRows) {
		return row{}, false, ErrProjectGone
	}
	if err != nil {
		return row{}, false, fmt.Errorf("objectkeys: read a project key: %w", err)
	}
	if version == nil {
		return row{}, hasKeys, nil
	}
	return row{
		ref:    objcrypt.KeyRef{Project: project, Version: uint32(*version)}, // the table holds 1 or more
		active: *active, provider: *provider,
		wrapped: objcrypt.WrappedKey{RootKeyID: *keyID, Ciphertext: envelope},
	}, hasKeys, nil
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
