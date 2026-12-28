package db_test

// Export positions and the security_audit retention row out of the app
// role's reach (issue 3673, shared 0391), against a real PostgreSQL with the
// owner, app and scheduler roles.
//
// The acceptance of the issue: the app role cannot write a position
// directly, cannot move a position past a row the export has not read
// through the owner functions, and cannot change the platform security_audit
// retention row. The export relay, running as the app role, still starts and
// advances its positions.
//
// Runs when ELITEA_TEST_DATABASE_URL names a role that can CREATE ROLE and
// CREATE DATABASE; skips otherwise (newTwoRoleDatabase).

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const (
	startPositionStatement   = `SELECT elitea_runtime.audit_export_position_start('admin_audit', $1::uuid, '', $2::bigint, $3::bigint)`
	advancePositionStatement = `SELECT elitea_runtime.audit_export_position_advance('admin_audit', $1::uuid, '',
	    $2::bigint, $3::bigint, $4::bigint, $5::bigint, NULL, NULL, NULL, 0)`
	rewindPositionStatement = `SELECT elitea_runtime.audit_export_position_rewind('admin_audit', $1::uuid, '', $2::bigint, $3::bigint)`
)

type exportPosition struct{ txid, id int64 }

func auditRowPosition(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id int64) exportPosition {
	t.Helper()
	at := exportPosition{id: id}
	if err := pool.QueryRow(ctx, `SELECT export_txid FROM centry.audit_events WHERE id = $1`, id).Scan(&at.txid); err != nil {
		t.Fatalf("read the export position of audit row %d: %v", id, err)
	}
	return at
}

func sinkPosition(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sinkID string) exportPosition {
	t.Helper()
	var at exportPosition
	if err := pool.QueryRow(ctx, `
SELECT last_txid, last_id FROM elitea_runtime.audit_export_cursors
 WHERE stream = 'admin_audit' AND sink_id = $1::uuid AND partition_key = ''`, sinkID).Scan(&at.txid, &at.id); err != nil {
		t.Fatalf("read the sink's position: %v", err)
	}
	return at
}

// waitReadable waits until every transaction up to txid has ended anywhere
// in the cluster: the export reads a row only then. The bound is the
// cluster's (transaction ids are), so another test's open transaction holds
// it back too; the wait therefore lasts until a few seconds before the
// subtest's own deadline, not a fixed time.
func waitReadable(t *testing.T, ctx context.Context, pool *pgxpool.Pool, txid int64) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	if until, ok := ctx.Deadline(); ok {
		deadline = until.Add(-5 * time.Second)
	}
	for {
		var readable bool
		if err := pool.QueryRow(ctx, `SELECT pg_snapshot_xmin(pg_current_snapshot())::text::bigint > $1`, txid).Scan(&readable); err != nil {
			t.Fatal(err)
		}
		if readable {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("transaction %d still holds the export bound", txid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// subtestContext bounds one subtest, so a hang in one does not spend the
// others' time.
func subtestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// countingSink settles every event it is sent.
type countingSink struct {
	mu     sync.Mutex
	events int
}

func (s *countingSink) Name() string { return "roles_positions" }

func (s *countingSink) Send(_ context.Context, events []auditexport.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events += len(events)
	return nil
}

func (s *countingSink) received() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.events
}

func TestTheAppRoleMovesExportPositionsOnlyThroughTheOwnerFunctions(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)
	_, scheduler := newSchedulerRole(t, ctx, d)

	var sinkID string
	if err := d.owner.QueryRow(ctx, `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin) VALUES ('roles_forged', 'webhook', 'operator')
RETURNING id::text`).Scan(&sinkID); err != nil {
		t.Fatalf("create a sink record: %v", err)
	}
	now := time.Now().UTC()
	read := auditRowPosition(t, ctx, d.app, insertAuditAsApp(t, ctx, d, now, "read by the export", nil, nil))

	t.Run("the app and scheduler roles cannot write a position directly", func(t *testing.T) {
		ctx := subtestContext(t)
		for name, statement := range map[string]string{
			"insert": `INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, partition_key, last_txid, last_id)
			            VALUES ('admin_audit', '` + sinkID + `', '', 9000000000000000000, 0)`,
			"update": `UPDATE elitea_runtime.audit_export_cursors SET last_txid = 9000000000000000000`,
			"ack":    `UPDATE elitea_runtime.audit_export_cursors SET ack_state = NULL`,
		} {
			_, err := d.app.Exec(ctx, statement)
			requireSQLState(t, "app role, "+name, err, insufficientPrivilege)
			_, err = scheduler.Exec(ctx, statement)
			requireSQLState(t, "scheduler role, "+name, err, insufficientPrivilege)
		}
		_, err := scheduler.Exec(ctx, startPositionStatement, sinkID, 0, 0)
		requireSQLState(t, "scheduler role, the start function", err, insufficientPrivilege)
	})

	t.Run("a start past the stream's head creates nothing", func(t *testing.T) {
		ctx := subtestContext(t)
		var created bool
		// Refused by returning false, not by an error: one refused start
		// must not stop the ensure statement for every other position.
		if err := d.app.QueryRow(ctx, startPositionStatement, sinkID, int64(9000000000000000000), 0).Scan(&created); err != nil || created {
			t.Fatalf("a start past the head: %v, %v; want nothing created", created, err)
		}
		if err := d.app.QueryRow(ctx, `SELECT elitea_runtime.audit_export_position_start('security_audit', $1::uuid, '0', 0, 5)`, sinkID).Scan(&created); err != nil || created {
			t.Fatalf("a security_audit start past the partition's head: %v, %v; want nothing created", created, err)
		}
		var positions int
		if err := d.app.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_cursors WHERE sink_id = $1::uuid`, sinkID).Scan(&positions); err != nil || positions != 0 {
			t.Fatalf("positions after the refused starts: %d (err %v); want none", positions, err)
		}
		_, err := d.app.Exec(ctx, `SELECT elitea_runtime.audit_export_position_start('not_a_stream', $1::uuid, '', 9000000000000000000, 0)`, sinkID)
		requireSQLState(t, "a start on a stream the functions do not know", err, insufficientPrivilege)
		if err := d.app.QueryRow(ctx, startPositionStatement, sinkID, 0, 0).Scan(&created); err != nil || !created {
			t.Fatalf("start at (0, 0) as the app role: %v, %v; want created", created, err)
		}
		if err := d.app.QueryRow(ctx, startPositionStatement, sinkID, read.txid, read.id).Scan(&created); err != nil || created {
			t.Fatalf("a second start: %v, %v; want the existing position kept", created, err)
		}
		if got := sinkPosition(t, ctx, d.app, sinkID); got != (exportPosition{}) {
			t.Fatalf("position after a second start: %+v; want (0, 0)", got)
		}
	})

	t.Run("the app role advances onto a row the export read", func(t *testing.T) {
		ctx := subtestContext(t)
		waitReadable(t, ctx, d.app, read.txid)
		var moved bool
		if err := d.app.QueryRow(ctx, advancePositionStatement, sinkID, 0, 0, read.txid, read.id).Scan(&moved); err != nil || !moved {
			t.Fatalf("advance onto a read row: %v, %v; want moved", moved, err)
		}
		// A stale compare-and-set moves nothing.
		if err := d.app.QueryRow(ctx, advancePositionStatement, sinkID, 0, 0, read.txid, read.id).Scan(&moved); err != nil || moved {
			t.Fatalf("a stale compare-and-set: %v, %v; want not moved", moved, err)
		}
	})

	t.Run("the app role cannot move a position past an unexported row", func(t *testing.T) {
		ctx := subtestContext(t)
		// A transaction that started before the next row and is still open.
		// It does not insert its audit row yet: every audit insert holds the
		// chain head's row lock (shared 0206) until it commits, so a second
		// writer would wait for it. It takes its transaction id now, so the
		// row it appends later sorts before the row committed below, in
		// export order: the export has not read it, and must not be passed.
		open, err := d.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = open.Rollback(context.WithoutCancel(ctx)) }()
		var openTxid int64
		if err := open.QueryRow(ctx, `SELECT pg_current_xact_id()::text::bigint`).Scan(&openTxid); err != nil {
			t.Fatalf("start the open transaction: %v", err)
		}
		later := auditRowPosition(t, ctx, d.app, insertAuditAsApp(t, ctx, d, now, "committed after", nil, nil))
		if later.txid <= openTxid {
			t.Fatalf("the committed row's transaction %d is not after the open one %d", later.txid, openTxid)
		}

		_, err = d.app.Exec(ctx, advancePositionStatement, sinkID, read.txid, read.id, later.txid, later.id)
		requireSQLState(t, "an advance past an open transaction", err, insufficientPrivilege)
		_, err = d.app.Exec(ctx, advancePositionStatement, sinkID, read.txid, read.id, int64(9000000000000000000), 0)
		requireSQLState(t, "an advance to a position that names no row", err, insufficientPrivilege)
		_, err = d.app.Exec(ctx, advancePositionStatement, sinkID, read.txid, read.id, read.txid, read.id+1_000_000)
		requireSQLState(t, "an advance to a made-up id", err, insufficientPrivilege)
		_, err = d.app.Exec(ctx, advancePositionStatement, sinkID, read.txid, read.id, 0, 0)
		requireSQLState(t, "an advance backward", err, insufficientPrivilege)
		if got := sinkPosition(t, ctx, d.app, sinkID); got != read {
			t.Fatalf("position after the refusals: %+v; want %+v", got, read)
		}

		// The open transaction now appends its row: it lands behind the
		// committed one in export order, which is what the refusal kept.
		var behind int64
		if err := open.QueryRow(ctx, `
INSERT INTO centry.audit_events (timestamp, event_type, action) VALUES ($1, 'admin_task', 'appended late')
RETURNING id`, now).Scan(&behind); err != nil {
			t.Fatalf("append the late row: %v", err)
		}
		if err := open.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if got := auditRowPosition(t, ctx, d.app, behind); got.txid >= later.txid {
			t.Fatalf("the late row's transaction %d; want before %d", got.txid, later.txid)
		}
		// Once every transaction up to the committed row ended, the export
		// reads both rows and the position may pass them.
		waitReadable(t, ctx, d.app, later.txid)
		var moved bool
		if err := d.app.QueryRow(ctx, advancePositionStatement, sinkID, read.txid, read.id, later.txid, later.id).Scan(&moved); err != nil || !moved {
			t.Fatalf("advance once the rows are read: %v, %v; want moved", moved, err)
		}
	})

	t.Run("a rewind moves a position back only", func(t *testing.T) {
		ctx := subtestContext(t)
		at := sinkPosition(t, ctx, d.app, sinkID)
		var moved bool
		if err := d.app.QueryRow(ctx, rewindPositionStatement, sinkID, int64(9000000000000000000), 0).Scan(&moved); err != nil || moved {
			t.Fatalf("a rewind forward: %v, %v; want not moved", moved, err)
		}
		if got := sinkPosition(t, ctx, d.app, sinkID); got != at {
			t.Fatalf("position after a rewind forward: %+v; want %+v", got, at)
		}
		if err := d.app.QueryRow(ctx, rewindPositionStatement, sinkID, read.txid, read.id).Scan(&moved); err != nil || !moved {
			t.Fatalf("a rewind back: %v, %v; want moved", moved, err)
		}
		// security_audit has no backfill, so nothing rewinds it.
		_, err := d.app.Exec(ctx, `SELECT elitea_runtime.audit_export_position_rewind('security_audit', $1::uuid, '0', 0, 0)`, sinkID)
		requireSQLState(t, "a rewind of a security_audit position", err, insufficientPrivilege)
		// A partition the sink holds no position on records nothing.
		var found bool
		if err := d.app.QueryRow(ctx, `SELECT elitea_runtime.audit_export_security_position_advance($1::uuid, '0', 1, NULL, 1, 0)`, sinkID).Scan(&found); err != nil || found {
			t.Fatalf("a security_audit record without a position: %v, %v; want false", found, err)
		}
	})

	t.Run("the export relay as the app role starts and advances its position", func(t *testing.T) {
		ctx := subtestContext(t)
		sink := &countingSink{}
		relay, err := auditexport.NewAuditEventsRelay(d.app, auditexport.AuditEventsConfig{
			Sinks:         []auditexport.Sink{sink},
			FromBeginning: true,
			BatchSize:     50,
			Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(relay.Close)
		last := auditRowPosition(t, ctx, d.app, insertAuditAsApp(t, ctx, d, now, "relayed", nil, nil))
		deadline := time.Now().Add(30 * time.Second)
		for {
			if _, err := relay.Drain(ctx); err != nil {
				t.Fatalf("drain as the app role: %v", err)
			}
			var at exportPosition
			err := d.app.QueryRow(ctx, `
SELECT c.last_txid, c.last_id FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE c.stream = 'admin_audit' AND k.name = $1 AND c.partition_key = ''`, sink.Name()).Scan(&at.txid, &at.id)
			if err == nil && at == last {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the relay's position: %+v (err %v); want %+v after %d events", at, err, last, sink.received())
			}
			time.Sleep(50 * time.Millisecond)
		}
		if sink.received() == 0 {
			t.Fatal("the relay sent nothing")
		}
	})
}

func TestTheAppRoleCannotChangeTheSecurityAuditRetentionRow(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)
	_, scheduler := newSchedulerRole(t, ctx, d)

	if _, err := d.owner.Exec(ctx, `
INSERT INTO elitea_runtime.retention_policy (data_class, scope, max_age_days, updated_by)
VALUES ('security_audit', 'platform', 365, '00000000-0000-0000-0000-000000000001')
ON CONFLICT (data_class) WHERE scope = 'platform' DO UPDATE SET max_age_days = 365, updated_by = '00000000-0000-0000-0000-000000000001'`); err != nil {
		t.Fatalf("save the policy as the owner: %v", err)
	}
	for name, statement := range map[string]string{
		"shorten": `UPDATE elitea_runtime.retention_policy SET max_age_days = 1
		             WHERE scope = 'platform' AND data_class = 'security_audit'`,
		"unsave": `UPDATE elitea_runtime.retention_policy SET updated_by = NULL
		            WHERE scope = 'platform' AND data_class = 'security_audit'`,
		"remove": `DELETE FROM elitea_runtime.retention_policy
		            WHERE scope = 'platform' AND data_class = 'security_audit'`,
		"upsert": `INSERT INTO elitea_runtime.retention_policy (data_class, scope, max_age_days, updated_by)
		            VALUES ('security_audit', 'platform', 1, '00000000-0000-0000-0000-000000000001')
		            ON CONFLICT (data_class) WHERE scope = 'platform' DO UPDATE SET max_age_days = 1`,
	} {
		_, err := d.app.Exec(ctx, statement)
		requireSQLState(t, "app role, "+name, err, insufficientPrivilege)
		_, err = scheduler.Exec(ctx, statement)
		requireSQLState(t, "scheduler role, "+name, err, insufficientPrivilege)
	}
	var maxDays int
	if err := d.owner.QueryRow(ctx, `SELECT max_age_days FROM elitea_runtime.retention_policy
		WHERE scope = 'platform' AND data_class = 'security_audit'`).Scan(&maxDays); err != nil || maxDays != 365 {
		t.Fatalf("the saved window: %d (err %v); want 365", maxDays, err)
	}

	maxDays = 400
	policy := retention.Policy{Class: retention.ClassSecurityAudit, MaxAgeDays: &maxDays}
	_, err := repos.NewRetentionPolicyRepo(d.app).SetPlatformPolicy(ctx, policy, objectids.UserIDFromTestNumber(1), nil)
	var apiErr *apierr.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "conflict" {
		t.Errorf("save on the app pool alone: err = %v; want the owner-only conflict", err)
	}
	saved, err := repos.NewRetentionPolicyRepo(d.app).WithAuditPolicyOwner(d.owner).SetPlatformPolicy(ctx, policy, objectids.UserIDFromTestNumber(1), nil)
	if err != nil || saved.MaxAgeDays == nil || *saved.MaxAgeDays != 400 {
		t.Fatalf("save on the owner pool: %+v, %v; want 400 days", saved, err)
	}
}
