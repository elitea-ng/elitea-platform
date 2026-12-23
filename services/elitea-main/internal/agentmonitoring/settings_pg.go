package agentmonitoring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RowQuerier is the part of a pool that PlatformStore uses.
type RowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// PlatformStore reads the section from centry.platform_config on every call:
// no cache, so a save of the switch applies to the next read.
type PlatformStore struct{ q RowQuerier }

// NewPlatformStore returns the store.
func NewPlatformStore(q RowQuerier) *PlatformStore { return &PlatformStore{q: q} }

// PlatformSettings reads the section. A database without the table is the zero
// settings (off); any other error is returned and the gate then reads nothing.
func (s *PlatformStore) PlatformSettings(ctx context.Context) (PlatformSettings, error) {
	if s == nil || s.q == nil {
		return PlatformSettings{}, errors.New("agent monitoring: no platform store")
	}
	values, err := s.Values(ctx)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
			return PlatformSettings{}, nil
		}
		return PlatformSettings{}, err
	}
	return ParsePlatformSettings(values), nil
}

// Values returns the stored keys of the section.
func (s *PlatformStore) Values(ctx context.Context) (map[string]any, error) {
	rows, err := s.q.Query(ctx, `SELECT key, value FROM centry.platform_config WHERE section = $1`, Section)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := map[string]any{}
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, fmt.Errorf("agent monitoring: the stored value of %s is not JSON: %w", key, err)
		}
		values[key] = decoded
	}
	return values, rows.Err()
}

var _ SettingsSource = (*PlatformStore)(nil)
