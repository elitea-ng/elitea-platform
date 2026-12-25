package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// StateDatabase is the prefix of the small database that the job creates with
// the admin DSN. It is neither the original nor the copy. A real run uses
// StateDatabaseFor, so that two deployments on one PostgreSQL server never share
// one run record, one lock or one set of saved GUIDs.
const StateDatabase = "elitea_upgrade"

// StateDatabaseFor is the name of the state database of the deployment whose
// main database is named in the list: elitea_upgrade_<main>. A name that would
// be longer than PostgreSQL allows is cut and ends with a hash of the whole
// name, so two long names stay different.
func StateDatabaseFor(databases []Database) string {
	main := ""
	for _, d := range databases {
		if d.Role == RoleMain {
			main = d.Name
		}
	}
	if main == "" {
		return StateDatabase
	}
	name := StateDatabase + "_" + main
	if len(name) <= 63 {
		return name
	}
	sum := sha256.Sum256([]byte(main))
	return name[:63-9] + "_" + hex.EncodeToString(sum[:4])
}

// lockKey is the advisory lock of the run: "upgrade1".
const lockKey int64 = 0x7570677261646531

const stateDDL = `
CREATE TABLE IF NOT EXISTS run (
    id           text PRIMARY KEY,
    epoch        bigint NOT NULL,
    state        text NOT NULL,
    phase        text NOT NULL,
    started_at   timestamptz NOT NULL,
    heartbeat_at timestamptz NOT NULL,
    doc          jsonb NOT NULL
);
CREATE TABLE IF NOT EXISTS saved (
    scope    text NOT NULL,
    kind     text NOT NULL,
    key      text NOT NULL,
    value    bytea NOT NULL,
    saved_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (scope, kind, key)
);
`

// PgStore is the StateStore on PostgreSQL. adminDSN is the DSN of a role that
// may CREATE DATABASE (the secret of dbInit). It never appears in a message.
type PgStore struct {
	adminDSN string
	database string
}

// NewPgStore makes the store. An empty DSN is allowed: Peek then says "no run"
// and Acquire refuses, so a converted database needs no admin DSN.
func NewPgStore(adminDSN string) *PgStore {
	return &PgStore{adminDSN: adminDSN, database: StateDatabase}
}

// NewPgStoreIn keeps the state in a database of another name. Tests use it, so
// that two of them never share one.
func NewPgStoreIn(adminDSN, database string) *PgStore {
	return &PgStore{adminDSN: adminDSN, database: database}
}

// Close does nothing: every session owns its connection.
func (s *PgStore) Close() error { return nil }

var errNoAdminDSN = Refusef("the upgrade needs an admin DSN (a role that may create databases) to keep its state; set ELITEA_UPGRADE_ADMIN_DATABASE_URL")

// maintenanceDatabase is the database that every PostgreSQL server has for
// administration.
const maintenanceDatabase = "postgres"

// AdminConfig reads the admin DSN. CloudNativePG writes "*" as the database in
// the Secret of its superuser ("any database"), and no database has that name:
// the maintenance database takes its place.
func AdminConfig(dsn string) (*pgx.ConnConfig, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// The cause of a parse error can hold the DSN, so it is not wrapped.
		return nil, fmt.Errorf("%w: the admin DSN is not a valid PostgreSQL URL", ErrUsage)
	}
	if cfg.Database == "*" {
		cfg.Database = maintenanceDatabase
	}
	return cfg, nil
}

// connect opens the state database, and creates it when create is set. It
// returns nil, nil when the database does not exist and create is not set.
func (s *PgStore) connect(ctx context.Context, create bool) (*pgx.Conn, error) {
	if s.adminDSN == "" {
		if create {
			return nil, errNoAdminDSN
		}
		return nil, nil
	}
	cfg, err := AdminConfig(s.adminDSN)
	if err != nil {
		return nil, err
	}
	stateCfg := cfg.Copy()
	stateCfg.Database = s.database
	conn, err := pgx.ConnectConfig(ctx, stateCfg)
	if err == nil {
		return conn, nil
	}
	if !isCode(err, "3D000") { // invalid_catalog_name: the database does not exist
		return nil, fmt.Errorf("connect to the state database: %w", err)
	}
	if !create {
		return nil, nil
	}
	admin, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect with the admin DSN: %w", err)
	}
	_, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{s.database}.Sanitize())
	_ = admin.Close(ctx)
	if err != nil && !isCode(err, "42P04") { // duplicate_database: another instance was first
		return nil, fmt.Errorf("create the state database: %w", err)
	}
	return pgx.ConnectConfig(ctx, stateCfg)
}

func isCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

const latestSQL = `SELECT doc FROM run ORDER BY started_at DESC, id DESC LIMIT 1`

func scanLatest(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (*Run, error) {
	var raw []byte
	err := q.QueryRow(ctx, latestSQL).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || isCode(err, "42P01") { // undefined_table
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var run Run
	if err := json.Unmarshal(raw, &run); err != nil {
		return nil, fmt.Errorf("read the run record: %w", err)
	}
	return &run, nil
}

// Peek reads the latest run and changes nothing.
func (s *PgStore) Peek(ctx context.Context) (*Run, error) {
	conn, err := s.connect(ctx, false)
	if err != nil || conn == nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	return scanLatest(ctx, conn)
}

// Acquire takes the run lock on a long-lived connection to the state database.
func (s *PgStore) Acquire(ctx context.Context, wait time.Duration) (Session, error) {
	conn, err := s.connect(ctx, true)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		var got bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, lockKey).Scan(&got); err != nil {
			_ = conn.Close(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("take the run lock: %w", err)
		}
		if got {
			break
		}
		if !time.Now().Before(deadline) {
			_ = conn.Close(context.WithoutCancel(ctx))
			return nil, ErrBusy
		}
		select {
		case <-ctx.Done():
			_ = conn.Close(context.WithoutCancel(ctx))
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	sess := &pgSession{conn: conn}
	// Only the holder of the lock changes the tables.
	if _, err := conn.Exec(ctx, stateDDL); err != nil {
		_ = sess.Release(ctx)
		return nil, fmt.Errorf("create the state tables: %w", err)
	}
	latest, err := scanLatest(ctx, conn)
	if err != nil {
		_ = sess.Release(ctx)
		return nil, err
	}
	if latest != nil && latest.State.Resumable() {
		// A new instance takes over: the epoch goes up, and the old one can no
		// longer write.
		latest.Epoch++
		if err := sess.store(ctx, latest, true); err != nil {
			_ = sess.Release(ctx)
			return nil, err
		}
	}
	sess.run = latest
	return sess, nil
}

// opTimeout bounds one state write. A cancelled context would make pgx close
// the connection, and with it the run lock, so a session call never takes the
// caller's cancellation: the record of a step that was cut off is what must
// still be written.
const opTimeout = 30 * time.Second

func detach(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
}

type pgSession struct {
	mu   sync.Mutex
	conn *pgx.Conn
	run  *Run
}

// store writes the record. When bump is set the epoch in the table is set to
// the record's without a check (Acquire); otherwise the stored epoch must be
// the record's own.
func (s *pgSession) store(ctx context.Context, run *Run, bump bool) error {
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	tx, err := s.conn.Begin(ctx)
	if err != nil {
		return s.lost(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if !bump {
		if err := checkEpoch(ctx, tx, run); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `
INSERT INTO run (id, epoch, state, phase, started_at, heartbeat_at, doc)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (id) DO UPDATE
   SET epoch = EXCLUDED.epoch, state = EXCLUDED.state, phase = EXCLUDED.phase,
       heartbeat_at = EXCLUDED.heartbeat_at, doc = EXCLUDED.doc`,
		run.ID, run.Epoch, string(run.State), string(run.Phase), run.Started, run.Heartbeat, raw)
	if err != nil {
		return s.lost(err)
	}
	if tag.RowsAffected() != 1 {
		return ErrStaleEpoch
	}
	return s.lost(tx.Commit(ctx))
}

// lost turns a broken connection into ErrLockLost: the lock lives as long as
// this connection.
func (s *pgSession) lost(err error) error {
	if err == nil {
		return nil
	}
	if s.conn.IsClosed() {
		return fmt.Errorf("%w: %v", ErrLockLost, err)
	}
	return err
}

func checkEpoch(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, run *Run) error {
	var epoch int64
	err := q.QueryRow(ctx, `SELECT epoch FROM run WHERE id = $1`, run.ID).Scan(&epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // a record that is written for the first time (Begin)
	}
	if err != nil {
		return err
	}
	if epoch != run.Epoch {
		return fmt.Errorf("%w: stored epoch %d, this instance %d", ErrStaleEpoch, epoch, run.Epoch)
	}
	return nil
}

func (s *pgSession) Latest() *Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run == nil {
		return nil
	}
	c := s.run.Clone()
	return &c
}

func (s *pgSession) Run() Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run == nil {
		return Run{}
	}
	return s.run.Clone()
}

func (s *pgSession) Begin(ctx context.Context, id string, databases []Database, now time.Time) (*Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := detach(ctx)
	defer cancel()
	if s.run != nil && s.run.State.Resumable() {
		return nil, fmt.Errorf("upgrade: run %s is still open and must be resumed", s.run.ID)
	}
	run := &Run{ID: id, Epoch: 1, State: StateActive, Phase: PhaseProbe, Databases: databases, Started: now, Heartbeat: now}
	if err := s.store(ctx, run, true); err != nil {
		return nil, err
	}
	s.run = run
	c := run.Clone()
	return &c, nil
}

func (s *pgSession) Update(ctx context.Context, mutate func(*Run)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := detach(ctx)
	defer cancel()
	if s.run == nil {
		return errors.New("upgrade: no run to update")
	}
	next := s.run.Clone()
	mutate(&next)
	next.ID, next.Epoch, next.Started = s.run.ID, s.run.Epoch, s.run.Started
	if err := s.store(ctx, &next, false); err != nil {
		return err
	}
	s.run = &next
	return nil
}

func (s *pgSession) Heartbeat(ctx context.Context, now time.Time) error {
	return s.Update(ctx, func(r *Run) { r.Heartbeat = now })
}

func (s *pgSession) Guard(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := detach(ctx)
	defer cancel()
	if s.run == nil {
		return nil
	}
	return s.lost(checkEpoch(ctx, s.conn, s.run))
}

func (s *pgSession) scope(sc Scope) string {
	if sc == ScopeStable || s.run == nil {
		return ""
	}
	return s.run.ID
}

func (s *pgSession) SaveOnce(ctx context.Context, sc Scope, kind, key string, value []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := detach(ctx)
	defer cancel()
	tx, err := s.conn.Begin(ctx)
	if err != nil {
		return nil, s.lost(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if s.run != nil {
		if err := checkEpoch(ctx, tx, s.run); err != nil {
			return nil, err
		}
	}
	var stored []byte
	// The no-op update makes the conflicting row come back: the saved value wins.
	err = tx.QueryRow(ctx, `
INSERT INTO saved (scope, kind, key, value) VALUES ($1, $2, $3, $4)
ON CONFLICT (scope, kind, key) DO UPDATE SET scope = saved.scope
RETURNING value`, s.scope(sc), kind, key, value).Scan(&stored)
	if err != nil {
		return nil, s.lost(err)
	}
	return stored, s.lost(tx.Commit(ctx))
}

func (s *pgSession) Saved(ctx context.Context, sc Scope, kind string) (map[string][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := detach(ctx)
	defer cancel()
	rows, err := s.conn.Query(ctx, `SELECT key, value FROM saved WHERE scope = $1 AND kind = $2`, s.scope(sc), kind)
	if err != nil {
		return nil, s.lost(err)
	}
	defer rows.Close()
	out := map[string][]byte{}
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key] = value
	}
	return out, rows.Err()
}

// Forget deletes every saved value of the scope. The run record stays: it says
// that the clean-up happened.
func (s *pgSession) Forget(ctx context.Context, sc Scope) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := detach(ctx)
	defer cancel()
	if sc == ScopeRun && s.run == nil {
		return nil // the scope of no run would be the stable one
	}
	if s.run != nil {
		if err := checkEpoch(ctx, s.conn, s.run); err != nil {
			return err
		}
	}
	_, err := s.conn.Exec(ctx, `DELETE FROM saved WHERE scope = $1`, s.scope(sc))
	return s.lost(err)
}

var _ Forgetter = (*pgSession)(nil)

// Release frees the lock: unlocking, then closing the session, which would free
// it as well if the unlock failed.
func (s *pgSession) Release(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn.IsClosed() {
		return nil
	}
	_, _ = s.conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, lockKey)
	return s.conn.Close(context.WithoutCancel(ctx))
}
