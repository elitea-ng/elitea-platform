package freshauth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// PostgresStore keeps the flows in elitea_auth.fresh_authentications
// (shared migration 0445).
type PostgresStore struct{ pool *pgxpool.Pool }

// NewPostgresStore builds the store over a pool.
func NewPostgresStore(pool *pgxpool.Pool) (*PostgresStore, error) {
	if pool == nil {
		return nil, errors.New("freshauth: a PostgreSQL pool is required")
	}
	return &PostgresStore{pool: pool}, nil
}

// skewSeconds is RequestSkew for the statements.
const skewSeconds = float64(RequestSkew / time.Second)

// Insert writes a new pending flow.
func (s *PostgresStore) Insert(ctx context.Context, row Row, _ time.Time) error {
	_, err := s.pool.Exec(ctx, `
INSERT INTO elitea_auth.fresh_authentications
    (id, user_id, request_id, method, return_to, started_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		row.ID, row.UserID, row.RequestID, string(row.Method), row.ReturnTo, row.StartedAt, row.ExpiresAt)
	return err
}

const selectRow = `
SELECT id, user_id, request_id, method, return_to, status, COALESCE(refusal, ''),
       COALESCE(saml_request_id, ''), started_at, expires_at, authenticated_at, completed_at
FROM elitea_auth.fresh_authentications`

func scanRow(row pgx.Row) (Row, error) {
	var (
		out                      Row
		method, status, refusal  string
		authenticated, completed *time.Time
	)
	if err := row.Scan(&out.ID, &out.UserID, &out.RequestID, &method, &out.ReturnTo, &status, &refusal,
		&out.SAMLRequestID, &out.StartedAt, &out.ExpiresAt, &authenticated, &completed); err != nil {
		return Row{}, err
	}
	out.Method, out.Status, out.Refusal = Method(method), Status(status), Refusal(refusal)
	if authenticated != nil {
		out.AuthenticatedAt = authenticated.UTC()
	}
	if completed != nil {
		out.CompletedAt = completed.UTC()
	}
	return out, nil
}

// Get reads a flow; ErrFlowUnknown when there is none.
func (s *PostgresStore) Get(ctx context.Context, id objectids.ObjectID) (Row, error) {
	row, err := scanRow(s.pool.QueryRow(ctx, selectRow+` WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, ErrFlowUnknown
	}
	if err != nil {
		return Row{}, fmt.Errorf("read a flow: %w", err)
	}
	return row, nil
}

// BindSAMLRequest sets the request ID of a pending SAML flow, once.
func (s *PostgresStore) BindSAMLRequest(ctx context.Context, id objectids.ObjectID, samlRequestID string, now time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
UPDATE elitea_auth.fresh_authentications SET saml_request_id = $2
WHERE id = $1 AND method = 'saml' AND status = 'pending' AND saml_request_id IS NULL AND expires_at > $3`,
		id, samlRequestID, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// Complete is the one statement that records a sign-in. Every condition of
// the rule is in its WHERE, so no reader sees a half-decided flow and two
// concurrent answers cannot both win.
func (s *PostgresStore) Complete(ctx context.Context, p CompleteParams) (bool, error) {
	if p.At.IsZero() {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `
UPDATE elitea_auth.fresh_authentications
SET status = 'authenticated',
    authenticated_at = LEAST($5::timestamptz, $6::timestamptz),
    completed_at = $6::timestamptz
WHERE id = $1 AND method = $2 AND user_id = $3 AND status = 'pending'
  AND expires_at > $6::timestamptz
  AND ($4 = '' OR saml_request_id = $4)
  AND ($2 <> 'saml' OR ($4 <> '' AND saml_request_id = $4))
  AND $5::timestamptz >= started_at - make_interval(secs => $7::float8)
  AND $5::timestamptz <= $6::timestamptz + make_interval(secs => $7::float8)`,
		p.ID, string(p.Method), p.UserID, p.SAMLRequestID, p.At, p.Now, skewSeconds)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// Refuse closes a pending flow.
func (s *PostgresStore) Refuse(ctx context.Context, id objectids.ObjectID, reason Refusal, now time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
UPDATE elitea_auth.fresh_authentications
SET status = 'refused', refusal = $2, completed_at = $3
WHERE id = $1 AND status = 'pending'`, id, string(reason), now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// Consume reads the result once.
func (s *PostgresStore) Consume(ctx context.Context, p ConsumeParams) (Row, bool, error) {
	var (
		row                                 Row
		method                              string
		authenticatedAt                     time.Time
		startedAt, expiresAt, completedTime time.Time
	)
	err := s.pool.QueryRow(ctx, `
UPDATE elitea_auth.fresh_authentications
SET status = 'consumed', consumed_at = $4::timestamptz
WHERE id = $1 AND user_id = $2 AND request_id = $3 AND status = 'authenticated'
  AND completed_at + make_interval(secs => $5::float8) > $4::timestamptz
RETURNING id, user_id, request_id, method, started_at, expires_at, authenticated_at, completed_at`,
		p.ID, p.UserID, p.RequestID, p.Now, float64(ResultLifetime/time.Second)).
		Scan(&row.ID, &row.UserID, &row.RequestID, &method, &startedAt, &expiresAt, &authenticatedAt, &completedTime)
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, false, nil
	}
	if err != nil {
		return Row{}, false, err
	}
	row.Method, row.Status = Method(method), StatusConsumed
	row.StartedAt, row.ExpiresAt, row.AuthenticatedAt, row.CompletedAt =
		startedAt.UTC(), expiresAt.UTC(), authenticatedAt.UTC(), completedTime.UTC()
	return row, true, nil
}

// Prune removes the flows that ended before the given time.
func (s *PostgresStore) Prune(ctx context.Context, before time.Time) error {
	_, err := s.pool.Exec(ctx, `
DELETE FROM elitea_auth.fresh_authentications
WHERE ctid IN (SELECT ctid FROM elitea_auth.fresh_authentications WHERE expires_at < $1 LIMIT 200)`, before)
	return err
}
