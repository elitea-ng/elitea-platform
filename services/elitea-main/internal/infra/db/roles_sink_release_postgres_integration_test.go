package db_test

// Releasing an export sink's hold only through the owner functions, with a
// security audit record (issue 3683, shared 0392), against a real
// PostgreSQL with the owner, app and scheduler roles.
//
// The acceptance of the issue: the app role cannot delete a position, or
// disable or delete a sink record, directly; the owner functions do it only
// when the same transaction wrote a security audit event about the sink;
// and the export's own lifecycle (retiring a sink no longer configured)
// still works as the app role and leaves that record.
//
// Runs when ELITEA_TEST_DATABASE_URL names a role that can CREATE ROLE and
// CREATE DATABASE; skips otherwise (newTwoRoleDatabase).

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
)

const (
	disableSinkStatement      = `SELECT elitea_runtime.audit_export_sink_disable($1::uuid)`
	enableSinkStatement       = `SELECT elitea_runtime.audit_export_sink_enable($1::uuid)`
	deleteSinkStatement       = `SELECT elitea_runtime.audit_export_sink_delete($1::uuid)`
	releasePositionsStatement = `SELECT elitea_runtime.audit_export_positions_release($1::uuid, $2::text)`
)

// namedSink settles every event it is sent, under its own name.
type namedSink struct {
	countingSink
	name string
}

func (s *namedSink) Name() string { return s.name }

// sinkEvents counts the security audit events about a sink with a
// principal.
func sinkEvents(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sinkID, principal string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.security_audit_outbox
 WHERE event -> 'data' ->> 'resource_type' = 'audit_export_sink'
   AND event -> 'data' ->> 'resource_id' = $1
   AND event -> 'data' ->> 'principal_ref' = $2`, sinkID, principal).Scan(&n); err != nil {
		t.Fatalf("count the sink's audit events: %v", err)
	}
	return n
}

func sinkEnabled(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sinkID string) bool {
	t.Helper()
	var enabled bool
	if err := pool.QueryRow(ctx, `SELECT enabled FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid`, sinkID).Scan(&enabled); err != nil {
		t.Fatalf("read the sink record: %v", err)
	}
	return enabled
}

func positionCount(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sinkID string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_cursors WHERE sink_id = $1::uuid`, sinkID).Scan(&n); err != nil {
		t.Fatalf("count the sink's positions: %v", err)
	}
	return n
}

// recordChange writes, in tx, the config.changed event of a person's
// change of the sink from enabled to enabled after, as elitea-main does
// (a change: RaiseSinkChange writes nothing for none).
func recordChange(t *testing.T, ctx context.Context, tx pgx.Tx, sinkID string, after bool) {
	t.Helper()
	before := auditexport.SinkState{ID: sinkID, Name: "roles_release", Origin: "operator", Type: "webhook", Enabled: true}
	changed := before
	changed.Enabled = after
	if _, err := auditexport.RaiseSinkChange(ctx, tx, nil, auditexport.SinkActor{UserID: 1}, &before, &changed, true); err != nil {
		t.Fatalf("write the sink change event: %v", err)
	}
}

func TestTheAppRoleReleasesASinkOnlyThroughTheOwnerFunctionsWithARecord(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)
	_, scheduler := newSchedulerRole(t, ctx, d)

	var sinkID, otherID string
	if err := d.owner.QueryRow(ctx, `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin) VALUES ('roles_release', 'webhook', 'operator')
RETURNING id::text`).Scan(&sinkID); err != nil {
		t.Fatalf("create a sink record: %v", err)
	}
	if err := d.owner.QueryRow(ctx, `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin) VALUES ('roles_release_other', 'webhook', 'operator')
RETURNING id::text`).Scan(&otherID); err != nil {
		t.Fatalf("create a second sink record: %v", err)
	}
	var created bool
	if err := d.app.QueryRow(ctx, startPositionStatement, sinkID, 0, 0).Scan(&created); err != nil || !created {
		t.Fatalf("start a position as the app role: %v, %v", created, err)
	}

	t.Run("the app and scheduler roles cannot release a hold directly", func(t *testing.T) {
		ctx := subtestContext(t)
		for name, statement := range map[string]string{
			"delete a position":  `DELETE FROM elitea_runtime.audit_export_cursors WHERE sink_id = '` + sinkID + `'`,
			"truncate positions": `TRUNCATE elitea_runtime.audit_export_cursors`,
			"disable the sink":   `UPDATE elitea_runtime.audit_export_sinks SET enabled = false WHERE id = '` + sinkID + `'`,
			"delete the sink":    `DELETE FROM elitea_runtime.audit_export_sinks WHERE id = '` + sinkID + `'`,
			"truncate sinks":     `TRUNCATE elitea_runtime.audit_export_sinks CASCADE`,
		} {
			_, err := d.app.Exec(ctx, statement)
			requireSQLState(t, "app role, "+name, err, insufficientPrivilege)
			_, err = scheduler.Exec(ctx, statement)
			requireSQLState(t, "scheduler role, "+name, err, insufficientPrivilege)
		}
		for name, statement := range map[string]string{
			"disable": disableSinkStatement, "delete": deleteSinkStatement, "enable": enableSinkStatement,
		} {
			_, err := scheduler.Exec(ctx, statement, sinkID)
			requireSQLState(t, "scheduler role, the "+name+" function", err, insufficientPrivilege)
		}
		if !sinkEnabled(t, ctx, d.owner, sinkID) || positionCount(t, ctx, d.owner, sinkID) != 1 {
			t.Fatal("the refused writes changed the sink or its position")
		}
		// The other columns stay the app role's: the admin and project
		// sink writes change them.
		requireAllowed(t, ctx, d.app, `UPDATE elitea_runtime.audit_export_sinks SET min_severity = min_severity, updated_at = now() WHERE id = $1::uuid`, sinkID)
	})

	t.Run("the functions refuse without a record of this transaction", func(t *testing.T) {
		ctx := subtestContext(t)
		_, err := d.app.Exec(ctx, disableSinkStatement, sinkID)
		requireSQLState(t, "a disable with no record", err, insufficientPrivilege)
		_, err = d.app.Exec(ctx, deleteSinkStatement, sinkID)
		requireSQLState(t, "a delete with no record", err, insufficientPrivilege)
		_, err = d.app.Exec(ctx, releasePositionsStatement, sinkID, nil)
		requireSQLState(t, "a release with no record", err, insufficientPrivilege)

		// A record about another sink does not count.
		tx, err := d.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		recordChange(t, ctx, tx, otherID, false)
		_, err = tx.Exec(ctx, disableSinkStatement, sinkID)
		requireSQLState(t, "a disable with another sink's record", err, insufficientPrivilege)
		_ = tx.Rollback(ctx)

		// A committed record of an earlier transaction does not count.
		tx, err = d.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		recordChange(t, ctx, tx, sinkID, true)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		_, err = d.app.Exec(ctx, disableSinkStatement, sinkID)
		requireSQLState(t, "a disable with an earlier transaction's record", err, insufficientPrivilege)
		if !sinkEnabled(t, ctx, d.owner, sinkID) || positionCount(t, ctx, d.owner, sinkID) != 1 {
			t.Fatal("a refused function changed the sink or its position")
		}
	})

	t.Run("with the record the app role disables, enables, releases and deletes", func(t *testing.T) {
		ctx := subtestContext(t)
		before := sinkEvents(t, ctx, d.owner, sinkID, "user:1")
		var done bool
		err := pgx.BeginFunc(ctx, d.app, func(tx pgx.Tx) error {
			recordChange(t, ctx, tx, sinkID, false)
			return tx.QueryRow(ctx, disableSinkStatement, sinkID).Scan(&done)
		})
		if err != nil || !done || sinkEnabled(t, ctx, d.owner, sinkID) {
			t.Fatalf("a recorded disable: %v, %v; want the sink disabled", done, err)
		}
		if got := sinkEvents(t, ctx, d.owner, sinkID, "user:1"); got != before+1 {
			t.Fatalf("audit events after the disable: %d; want %d", got, before+1)
		}
		// Enabling releases nothing and needs no record.
		if err := d.app.QueryRow(ctx, enableSinkStatement, sinkID).Scan(&done); err != nil || !done || !sinkEnabled(t, ctx, d.owner, sinkID) {
			t.Fatalf("an enable: %v, %v; want the sink enabled", done, err)
		}
		var released int64
		err = pgx.BeginFunc(ctx, d.app, func(tx pgx.Tx) error {
			recordChange(t, ctx, tx, sinkID, false)
			return tx.QueryRow(ctx, releasePositionsStatement, sinkID, "admin_audit").Scan(&released)
		})
		if err != nil || released != 1 || positionCount(t, ctx, d.owner, sinkID) != 0 {
			t.Fatalf("a recorded release: %d, %v; want one position released", released, err)
		}
		// A record written inside a savepoint is still this transaction's.
		err = pgx.BeginFunc(ctx, d.app, func(tx pgx.Tx) error {
			sp, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			recordChange(t, ctx, sp, sinkID, false)
			if err := sp.Commit(ctx); err != nil {
				return err
			}
			return tx.QueryRow(ctx, deleteSinkStatement, sinkID).Scan(&done)
		})
		if err != nil || !done {
			t.Fatalf("a recorded delete: %v, %v; want the sink deleted", done, err)
		}
		var left int
		if err := d.owner.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid`, sinkID).Scan(&left); err != nil || left != 0 {
			t.Fatalf("the deleted sink's records: %d (err %v); want none", left, err)
		}
	})

	t.Run("the export relay as the app role retires a sink no longer configured, with its record", func(t *testing.T) {
		ctx := subtestContext(t)
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		kept, gone := &namedSink{name: "roles_kept"}, &namedSink{name: "roles_gone"}
		first, err := auditexport.NewAuditEventsRelay(d.app, auditexport.AuditEventsConfig{
			Sinks: []auditexport.Sink{kept, gone}, FromBeginning: true, BatchSize: 50, Logger: logger,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := first.Drain(ctx); err != nil {
			t.Fatalf("drain with both sinks as the app role: %v", err)
		}
		// The relay holds its stream's lock until closed.
		first.Close()
		var goneID string
		if err := d.owner.QueryRow(ctx, `SELECT id::text FROM elitea_runtime.audit_export_sinks WHERE name = 'roles_gone'`).Scan(&goneID); err != nil {
			t.Fatalf("the configured sink's record: %v", err)
		}
		second, err := auditexport.NewAuditEventsRelay(d.app, auditexport.AuditEventsConfig{
			Sinks: []auditexport.Sink{kept}, FromBeginning: true, BatchSize: 50, Logger: logger,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(second.Close)
		if _, err := second.Drain(ctx); err != nil {
			t.Fatalf("drain with one sink as the app role: %v", err)
		}
		var left int
		if err := d.owner.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid`, goneID).Scan(&left); err != nil || left != 0 {
			t.Fatalf("the retired sink's records: %d (err %v); want none", left, err)
		}
		if got := sinkEvents(t, ctx, d.owner, goneID, "system:operator_sink_retired"); got != 1 {
			t.Fatalf("audit events of the retiring: %d; want 1", got)
		}
		// A second pass finds nothing to retire and records nothing more.
		if _, err := second.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		if got := sinkEvents(t, ctx, d.owner, goneID, "system:operator_sink_retired"); got != 1 {
			t.Fatalf("audit events after a second pass: %d; want 1", got)
		}
	})
}
