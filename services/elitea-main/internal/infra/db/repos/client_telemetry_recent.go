package repos

// The recent window of client error reports (ADR-0058 §12, story E9.1c,
// issue 2698; shared 0347).
//
// Every accepted report of POST /api/v2/telemetry/client is written here,
// already scrubbed, for the admin console's Client health card (E9.12). The
// window is bounded on every insert, in the inserting transaction: rows
// older than the age bound go, then every row past the newest MaxRows, the
// oldest first. A transaction-scoped advisory lock serialises the inserts
// of every Main replica, so two concurrent inserts never both read a window
// one row under the cap.
//
// The window holds the sender's user id (decision 7 lists it as erasure
// data): the account delete calls ClearUsers in its own transaction, through
// the security signal eraser (securitysignal.TelemetryWindowCleaner).

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The bounds of the window (ADR-0058 E9.1c).
const (
	ClientTelemetryRecentMaxRows = 5000
	ClientTelemetryRecentMaxAge  = 7 * 24 * time.Hour
)

// clientTelemetryRecentLock is the advisory lock key of the window's
// inserts: an arbitrary constant no other lock in Main uses
// ("ctrecent" in ASCII).
const clientTelemetryRecentLock int64 = 0x6374726563656e74

// ClientTelemetryRecentEntry is one row of the window: the scrubbed fields of
// one report and its sender. Route and SupportReference are empty when the
// report had none.
type ClientTelemetryRecentEntry struct {
	ReceivedAt       time.Time
	ClientKind       string
	AppVersion       string
	Platform         string
	ErrorClass       string
	Message          string
	Route            string
	SupportReference string
	UserID           objectids.UserID
}

// ClientTelemetryRecentDB is the part of a pool the window writes with.
type ClientTelemetryRecentDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// ClientTelemetryEraseExecer is the part of a pgx.Tx ClearUsers writes with.
type ClientTelemetryEraseExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ClientTelemetryRecent is the window's store.
type ClientTelemetryRecent struct {
	db      ClientTelemetryRecentDB
	maxRows int
	maxAge  time.Duration
}

// NewClientTelemetryRecent builds the store with the bounds of the ADR. A
// nil db is allowed: such a store only clears (ClearUsers takes the caller's
// transaction) and refuses Insert.
func NewClientTelemetryRecent(db ClientTelemetryRecentDB) *ClientTelemetryRecent {
	return &ClientTelemetryRecent{db: db, maxRows: ClientTelemetryRecentMaxRows, maxAge: ClientTelemetryRecentMaxAge}
}

// ErrNoClientTelemetryDB is Insert on a store built without a database.
var ErrNoClientTelemetryDB = errors.New("client telemetry window: no database")

const insertClientTelemetryRecentSQL = `
INSERT INTO elitea_runtime.client_telemetry_recent
    (received_at, client_kind, app_version, platform, error_class, message,
     route_template, support_reference, user_id)
VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), NULLIF($8, ''), $9)`

// trimClientTelemetryRecentSQL deletes every row older than the age bound
// ($1 seconds before now) and every row past the newest $2, newest by
// received_at then id.
const trimClientTelemetryRecentSQL = `
DELETE FROM elitea_runtime.client_telemetry_recent
 WHERE received_at < now() - ($1::double precision * interval '1 second')
    OR id IN (SELECT id FROM elitea_runtime.client_telemetry_recent
               ORDER BY received_at DESC, id DESC
              OFFSET $2)`

// Insert writes one entry and trims the window to its bounds, in one
// transaction. It answers how many rows the trim deleted.
func (r *ClientTelemetryRecent) Insert(ctx context.Context, entry ClientTelemetryRecentEntry) (trimmed int64, err error) {
	if r == nil || r.db == nil {
		return 0, ErrNoClientTelemetryDB
	}
	if !entry.UserID.Valid() {
		return 0, fmt.Errorf("client telemetry window: %w", ErrInvalidClientTelemetryUser)
	}
	receivedAt := entry.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = time.Now()
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("client telemetry window: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, clientTelemetryRecentLock); err != nil {
		return 0, fmt.Errorf("client telemetry window: lock: %w", err)
	}
	if _, err := tx.Exec(ctx, insertClientTelemetryRecentSQL,
		receivedAt.UTC(), entry.ClientKind, entry.AppVersion, entry.Platform, entry.ErrorClass, entry.Message,
		entry.Route, entry.SupportReference, entry.UserID); err != nil {
		return 0, fmt.Errorf("client telemetry window: insert: %w", err)
	}
	tag, err := tx.Exec(ctx, trimClientTelemetryRecentSQL, r.maxAge.Seconds(), r.maxRows)
	if err != nil {
		return 0, fmt.Errorf("client telemetry window: trim: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("client telemetry window: commit: %w", err)
	}
	return tag.RowsAffected(), nil
}

// ErrInvalidClientTelemetryUser is an entry with no sender.
var ErrInvalidClientTelemetryUser = errors.New("the entry names no user")

// ClearUsers deletes every entry of the given users in tx, the account
// delete's transaction (securitysignal.TelemetryWindowCleaner). Ids that are
// not positive are ignored; no row is not an error.
func (r *ClientTelemetryRecent) ClearUsers(ctx context.Context, tx pgx.Tx, userIDs []objectids.UserID) error {
	if tx == nil {
		return errors.New("client telemetry window: no transaction")
	}
	_, err := ClearClientTelemetryUsers(ctx, tx, userIDs)
	return err
}

// ClearClientTelemetryUsers deletes the users' entries with execer and
// answers how many rows went.
func ClearClientTelemetryUsers(ctx context.Context, execer ClientTelemetryEraseExecer, userIDs []objectids.UserID) (int64, error) {
	ids := make([]objectids.UserID, 0, len(userIDs))
	for _, id := range userIDs {
		if id.Valid() {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := execer.Exec(ctx,
		`DELETE FROM elitea_runtime.client_telemetry_recent WHERE user_id = ANY($1::uuid[])`, ids)
	if err != nil {
		return 0, fmt.Errorf("client telemetry window: clear users: %w", err)
	}
	return tag.RowsAffected(), nil
}
