package upgradesettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Executor is the part of a connection, a pool or a transaction that Save needs.
type Executor interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Querier is the part that Load needs.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// savedBy is the updated_by of a row that the upgrade wrote.
const savedBy = "upgrade"

// Save writes the entry of a setting. A second save of the same key replaces the
// first, so a run that is made again leaves one row.
func Save(ctx context.Context, ex Executor, key string, e Entry) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err := ex.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ($1, $2, $3::jsonb, (now() AT TIME ZONE 'UTC'), $4)
ON CONFLICT (section, key)
DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by`,
		Section, key, string(raw), savedBy); err != nil {
		return fmt.Errorf("store the setting %q: %w", key, err)
	}
	return nil
}

// Load reads every stored entry by key. A database that has no such table, or no
// rows, has no entries: a platform that was never upgraded has none.
func Load(ctx context.Context, q Querier) (map[string]Entry, error) {
	rows, err := q.Query(ctx, `SELECT key, value FROM centry.platform_config WHERE section = $1`, Section)
	if err != nil {
		if missing(err) {
			return map[string]Entry{}, nil
		}
		return nil, fmt.Errorf("read the stored settings: %w", err)
	}
	defer rows.Close()
	out := map[string]Entry{}
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		var e Entry
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, fmt.Errorf("read the stored setting %q: %w", key, err)
		}
		out[key] = e
	}
	if err := rows.Err(); err != nil {
		if missing(err) {
			return map[string]Entry{}, nil
		}
		return nil, fmt.Errorf("read the stored settings: %w", err)
	}
	return out, nil
}

// missing is "undefined table" or "undefined schema".
func missing(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}
