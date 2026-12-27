package freshauth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// Insert writes a new pending flow unless the person has maxOpen open ones.
// The count and the insert are one statement.
func (s *PostgresStore) Insert(ctx context.Context, row Row, now time.Time, maxOpen int) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
INSERT INTO elitea_auth.fresh_authentications
    (id, user_id, request_id, session_digest, method, return_to, started_at, expires_at)
SELECT $1, $2, $3, $4, $5, $6, $7, $8
WHERE (SELECT count(*) FROM elitea_auth.fresh_authentications
       WHERE user_id = $2 AND status IN ('pending', 'authenticated') AND expires_at > $9) < $10`,
		row.ID, row.UserID, row.RequestID, row.SessionDigest, string(row.Method), row.ReturnTo,
		row.StartedAt, row.ExpiresAt, now, maxOpen)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

const selectRow = `
SELECT id, user_id, request_id, session_digest, attempts, method, return_to, status, COALESCE(refusal, ''),
       COALESCE(saml_request_id, ''), started_at, expires_at, authenticated_at, completed_at
FROM elitea_auth.fresh_authentications`

func scanRow(row pgx.Row) (Row, error) {
	var (
		out                      Row
		method, status, refusal  string
		authenticated, completed *time.Time
	)
	if err := row.Scan(&out.ID, &out.UserID, &out.RequestID, &out.SessionDigest, &out.Attempts, &method, &out.ReturnTo, &status, &refusal,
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

// BindSAMLRequest sets the request ID of a pending SAML flow; a later one
// replaces an earlier one.
func (s *PostgresStore) BindSAMLRequest(ctx context.Context, id objectids.ObjectID, samlRequestID string, now time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
UPDATE elitea_auth.fresh_authentications SET saml_request_id = $2
WHERE id = $1 AND method = 'saml' AND status = 'pending' AND expires_at > $3`,
		id, samlRequestID, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// CountAttempt takes one password entry of a pending Form flow.
func (s *PostgresStore) CountAttempt(ctx context.Context, id objectids.ObjectID, now time.Time, max int) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
UPDATE elitea_auth.fresh_authentications SET attempts = attempts + 1
WHERE id = $1 AND method = 'form' AND status = 'pending' AND expires_at > $2 AND attempts < $3`,
		id, now, max)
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
  AND session_digest = $8
  AND expires_at > $6::timestamptz
  AND ($4 = '' OR saml_request_id = $4)
  AND ($2 <> 'saml' OR ($4 <> '' AND saml_request_id = $4))
  AND $5::timestamptz >= started_at - make_interval(secs => $7::float8)
  AND $5::timestamptz <= $6::timestamptz + make_interval(secs => $7::float8)`,
		p.ID, string(p.Method), p.UserID, p.SAMLRequestID, p.At, p.Now, skewSeconds, p.SessionDigest)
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
WHERE id = $1 AND user_id = $2 AND request_id = $3 AND session_digest = $6 AND status = 'authenticated'
  AND completed_at + make_interval(secs => $5::float8) > $4::timestamptz
RETURNING id, user_id, request_id, method, started_at, expires_at, authenticated_at, completed_at`,
		p.ID, p.UserID, p.RequestID, p.Now, float64(ResultLifetime/time.Second), p.SessionDigest).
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

// Prune removes up to limit flows that ended before the given time.
func (s *PostgresStore) Prune(ctx context.Context, before time.Time, limit int) (int, error) {
	tag, err := s.pool.Exec(ctx, `
DELETE FROM elitea_auth.fresh_authentications
WHERE ctid IN (SELECT ctid FROM elitea_auth.fresh_authentications WHERE expires_at < $1 LIMIT $2)`, before, limit)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// ErasureExecer is the part of a pgx.Tx the erasure of a deleted person's
// flows writes with.
type ErasureExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// EraseUsers removes every flow of the given people, in the transaction that
// deletes their accounts, and answers how many it removed. The table has no
// foreign key (shared migration 0445), so the deletion of an account does not
// reach it by itself.
func EraseUsers(ctx context.Context, tx ErasureExecer, users []objectids.UserID) (int64, error) {
	if len(users) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx,
		`DELETE FROM elitea_auth.fresh_authentications WHERE user_id = ANY($1::uuid[])`, objectids.PGs(users))
	if err != nil {
		return 0, fmt.Errorf("freshauth: erase the flows of deleted people: %w", err)
	}
	return tag.RowsAffected(), nil
}
