package adminmcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
)

// RowQuerier is what the refusal reader needs of a pool.
type RowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// PostgresRefusals reads the refused rows of `centry.audit_events` by their
// trace id, which is the request id the refusal answered with.
type PostgresRefusals struct{ pool RowQuerier }

// NewPostgresRefusals reads from pool.
func NewPostgresRefusals(pool RowQuerier) *PostgresRefusals { return &PostgresRefusals{pool: pool} }

// Refusal implements RefusalSource. Only a row the step runner wrote as a
// refusal is one: another error row of the same trace (a failed read, a call
// with bad arguments) is not. The owner restriction is part of the
// query, so a row of somebody else is never read, let alone returned.
func (p *PostgresRefusals) Refusal(ctx context.Context, requestID string, person objectids.UserID, ownerOnly bool) (RefusalRow, bool, error) {
	if p == nil || p.pool == nil {
		return RefusalRow{}, false, errors.New("adminmcp: no audit reader is composed")
	}
	var (
		row                                         RefusalRow
		status                                      *int32
		method, route, entityType, entityName, tool *string
	)
	err := p.pool.QueryRow(ctx, `
SELECT timestamp, status_code, http_method, http_route, entity_type, entity_name, tool
FROM centry.audit_events
WHERE trace_id = $1 AND entity_type = $4 AND is_error AND ($3::boolean IS NOT TRUE OR user_guid = $2)
ORDER BY timestamp DESC
LIMIT 1`, requestID, person, ownerOnly, steprunner.EntityTypeRefusal).Scan(&row.At, &status, &method, &route, &entityType, &entityName, &tool)
	if errors.Is(err, pgx.ErrNoRows) {
		return RefusalRow{}, false, nil
	}
	if err != nil {
		return RefusalRow{}, false, fmt.Errorf("read the refused audit row of a request: %w", err)
	}
	if status != nil {
		row.Status = int(*status)
	}
	row.Method, row.Route = deref(method), deref(route)
	row.EntityType, row.EntityName, row.Tool = deref(entityType), deref(entityName), deref(tool)
	return row, true, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
