package auditexport

// Shared 0305 (issue #2482, ADR-0058 E11.2a): export sinks become records and
// the cursor is keyed by (stream, sink_id, partition_key). These tests build a
// database from the corpus WITHOUT 0305, seed it in the old form (cursor rows
// keyed by a sink name, dead letters), then apply the real runner, as an
// upgrade does. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	sinkRecordsMigration = "shared/0305_audit_export_sink_records.sql"
	sinkFiltersMigration = "shared/0378_audit_export_sink_filters.sql"
)

// withoutFile is the migration corpus with some files left out: the file
// under test and the later files that need what it creates (an upgrade from
// before the file applies them in order).
type withoutFile struct {
	fs.FS
	skip []string
}

func (w withoutFile) Open(name string) (fs.File, error) {
	if slices.Contains(w.skip, name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return w.FS.Open(name)
}

func (w withoutFile) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(w.FS, name)
	if err != nil {
		return nil, err
	}
	kept := entries[:0:0]
	for _, entry := range entries {
		if !slices.Contains(w.skip, name+"/"+entry.Name()) {
			kept = append(kept, entry)
		}
	}
	return kept, nil
}

var (
	preSinkRecordsOnce     sync.Once
	preSinkRecordsTemplate string
	preSinkRecordsErr      error
)

// newPreSinkRecordsPool is a database built from the bootstrap schema and
// every migration but 0305.
func newPreSinkRecordsPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the audit export integration tests", databaseURLEnv)
	}
	preSinkRecordsOnce.Do(func() {
		bootstrap, err := os.ReadFile(bootstrapSchema)
		if err != nil {
			preSinkRecordsErr = err
			return
		}
		ctx, cancel := dbtest.BuildContext(context.Background())
		defer cancel()
		adminPool, err := pgxpool.New(ctx, databaseURL)
		if err != nil {
			preSinkRecordsErr = err
			return
		}
		defer adminPool.Close()
		preSinkRecordsTemplate, preSinkRecordsErr = dbtest.EnsureTemplate(ctx, adminPool, dbtest.Spec{
			// 0313 and 0378 add columns to 0305's table, so they wait for 0305.
			Files: withoutFile{FS: platformmigrations.Files, skip: []string{sinkRecordsMigration, signalSwitchMigration, sinkFiltersMigration}},
			Seed:  string(bootstrap),
		})
	})
	if preSinkRecordsErr != nil {
		t.Fatalf("build the pre-0305 template: %v", preSinkRecordsErr)
	}
	return newExportPoolFrom(t, preSinkRecordsTemplate)
}

// applySinkRecordsMigration applies 0305 through the ledgered runner, then
// executes the file once more, so every test also proves it idempotent.
func applySinkRecordsMigration(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := migrate.New(pool, platformmigrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("apply 0305: %v", err)
	}
	body, err := fs.ReadFile(platformmigrations.Files, sinkRecordsMigration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("re-apply 0305: %v", err)
	}
	// The relay of this release reads GUID project columns.
	retypeExportProjectColumns(t, pool)
}

type sinkRecord struct {
	typ, origin string
	enabled     bool
	seededFresh *bool
}

func sinkRecords(t *testing.T, pool *pgxpool.Pool) map[string]sinkRecord {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT name, type, origin, enabled, seeded_fresh FROM elitea_runtime.audit_export_sinks`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]sinkRecord{}
	for rows.Next() {
		var name string
		var r sinkRecord
		if err := rows.Scan(&name, &r.typ, &r.origin, &r.enabled, &r.seededFresh); err != nil {
			t.Fatal(err)
		}
		out[name] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func installFresh(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	var fresh bool
	if err := pool.QueryRow(context.Background(),
		`SELECT fresh FROM elitea_runtime.audit_export_install`).Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	return fresh
}

// assertDeadLettersNameSinks fails when a distinct dead-letter sink name has
// no sink record.
func assertDeadLettersNameSinks(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT DISTINCT d.sink FROM elitea_runtime.audit_export_dead_letters d
 WHERE NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_sinks k WHERE k.name = d.sink)
 ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var orphans []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		orphans = append(orphans, name)
	}
	if len(orphans) > 0 {
		t.Fatalf("dead letters name sinks with no record: %v", orphans)
	}
}

func insertOldDeadLetter(t *testing.T, pool *pgxpool.Pool, sink string, id int) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.audit_export_dead_letters (source_ref, event_id, sink, reason, attempts, event)
VALUES ($1, $2, $3, 'receiver answered 400', 5, '{}'::jsonb)`,
		fmt.Sprintf("admin_audit:%d", id), fmt.Sprintf("evt-%d", id), sink); err != nil {
		t.Fatal(err)
	}
}

func boolp(v bool) *bool { return &v }

func sameFresh(a, b *bool) bool { return a != nil && b != nil && *a == *b }

// An upgrade with otlp and webhook positions: both are carried over exactly,
// the relay sends nothing it had already sent, and every dead letter names a
// record (the "decode" label included).
func TestSinkRecordsMigrationCarriesPositionsAndReExportsNothing(t *testing.T) {
	pool := newPreSinkRecordsPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO auth_core__user (email, name) VALUES ('person@example.com', 'Person')`); err != nil {
		t.Fatal(err)
	}
	insertAudit(t, pool, 5, time.Hour)
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink, last_txid, last_id)
SELECT 'admin_audit', s.sink, e.export_txid, e.id
  FROM (SELECT export_txid, id FROM centry.audit_events ORDER BY export_txid DESC, id DESC LIMIT 1) e
 CROSS JOIN unnest(ARRAY['otlp', 'webhook']) AS s(sink)`); err != nil {
		t.Fatal(err)
	}
	var before position
	if err := pool.QueryRow(ctx, `SELECT last_txid, last_id FROM elitea_runtime.audit_export_cursors WHERE sink = 'otlp'`).
		Scan(&before.txid, &before.id); err != nil {
		t.Fatal(err)
	}
	insertOldDeadLetter(t, pool, "webhook", 1)
	insertOldDeadLetter(t, pool, DecodeSinkName, 2)

	applySinkRecordsMigration(t, pool)

	for _, sink := range []string{"otlp", "webhook"} {
		if got := cursor(t, pool, sink); got != before {
			t.Fatalf("%s position after 0305 = %+v, want the carried-over %+v", sink, got, before)
		}
	}
	var partitions, seqs int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE partition_key <> ''), count(*) FILTER (WHERE delivery_seq <> 0)
  FROM elitea_runtime.audit_export_cursors`).Scan(&partitions, &seqs); err != nil || partitions != 0 || seqs != 0 {
		t.Fatalf("carried-over cursors: %d with a partition, %d with a delivery_seq, %v", partitions, seqs, err)
	}
	if installFresh(t, pool) {
		t.Fatal("a database with a real account was recorded as a fresh install")
	}
	got := sinkRecords(t, pool)
	want := map[string]sinkRecord{
		"otlp":         {typ: "otlp", origin: "operator", enabled: true, seededFresh: boolp(false)},
		"webhook":      {typ: "webhook", origin: "operator", enabled: true, seededFresh: boolp(false)},
		DecodeSinkName: {typ: "internal", origin: "operator", enabled: false, seededFresh: boolp(false)},
	}
	if len(got) != len(want) {
		t.Fatalf("sink records = %+v, want %+v", got, want)
	}
	for name, w := range want {
		g, ok := got[name]
		if !ok || g.typ != w.typ || g.origin != w.origin || g.enabled != w.enabled || !sameFresh(g.seededFresh, w.seededFresh) {
			t.Fatalf("sink %s = %+v, want %+v", name, g, w)
		}
	}
	assertDeadLettersNameSinks(t, pool)

	otlp, webhook := &flakySink{name: "otlp"}, &flakySink{name: "webhook"}
	relay := newRelay(t, pool, otlp, func(c *AuditEventsConfig) { c.Sinks = []Sink{otlp, webhook} })
	if n, err := relay.Drain(ctx); err != nil || n != 0 {
		t.Fatalf("first pass after 0305 settled %d events (err %v); want zero, nothing is re-exported", n, err)
	}
	if len(otlp.refs())+len(webhook.refs()) != 0 {
		t.Fatalf("re-exported after 0305: otlp %v, webhook %v", otlp.refs(), webhook.refs())
	}
	if n, err := relay.Drain(ctx); err != nil || n != 0 {
		t.Fatalf("a later pass settled %d events (err %v); want zero, nothing is re-exported", n, err)
	}
	fresh := insertAudit(t, pool, 2, 0)
	// Two per sink; the exact refs are checked below.
	drainEach(t, relay, []recordSink{otlp, webhook}, 2)
	for _, sink := range []*flakySink{otlp, webhook} {
		if refs := sink.refs(); strings.Join(refs, ",") != ref(fresh[0])+","+ref(fresh[1]) {
			t.Fatalf("%s received %v, want only the two new rows", sink.Name(), refs)
		}
	}
	if n := len(sinkRecords(t, pool)); n != 3 {
		t.Fatalf("%d sink records after the relay ran, want 3", n)
	}
	assertDeadLettersNameSinks(t, pool)
}

// The install fact is the migration's: elitea_runtime.is_fresh_install() as
// it answered when 0305 ran. Only an untouched bootstrap seed account (or no
// account) is fresh. Sink records the relay seeds later carry that fact, even
// when a real account exists by then.
func TestSinkRecordsSeededFreshFollowsTheInstallFact(t *testing.T) {
	cases := []struct {
		name  string
		setup string
		fresh bool
		// partial: a smaller account table, as some test templates build
		// (the relay's later-account step is skipped).
		partial bool
	}{
		{"account table without last_login or provider links", `ALTER TABLE auth_core__user DROP COLUMN last_login; DROP TABLE auth_core__user_provider CASCADE`, true, true},
		{"account table without last_login, and one more account", `ALTER TABLE auth_core__user DROP COLUMN last_login; DROP TABLE auth_core__user_provider CASCADE; INSERT INTO auth_core__user (email, name) VALUES ('person@example.com', 'Person')`, false, true},
		{"no account table", `DROP TABLE auth_core__user CASCADE`, true, true},
		{"account table without an email column", `ALTER TABLE auth_core__user DROP COLUMN email CASCADE`, false, true},
		{"untouched seed account only", ``, true, false},
		{"no account", `TRUNCATE auth_core__user CASCADE`, true, false},
		{"seed account and one more", `INSERT INTO auth_core__user (email, name) VALUES ('person@example.com', 'Person')`, false, false},
		{"seed account e-mail changed", `UPDATE auth_core__user SET email = 'owner@example.com' WHERE id = '00000000-0000-0000-0000-000000000001'`, false, false},
		{"seed account signed in", `UPDATE auth_core__user SET last_login = now() AT TIME ZONE 'UTC' WHERE id = '00000000-0000-0000-0000-000000000001'`, false, false},
		{"seed account linked to a provider", `INSERT INTO auth_core__user_provider (user_id, provider_ref) VALUES ('00000000-0000-0000-0000-000000000001', 'oidc:abc')`, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := newPreSinkRecordsPool(t)
			ctx := context.Background()
			var accounts int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM auth_core__user`).Scan(&accounts); err != nil || accounts != 1 {
				t.Fatalf("the bootstrap schema seeds %d accounts (%v); this test assumes the one seed account", accounts, err)
			}
			if tc.setup != "" {
				if _, err := pool.Exec(ctx, tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			// A sink removed before the upgrade left a dead letter, no cursor.
			insertOldDeadLetter(t, pool, "webhook", 1)
			applySinkRecordsMigration(t, pool)
			if got := installFresh(t, pool); got != tc.fresh {
				t.Fatalf("install fresh = %v, want %v", got, tc.fresh)
			}
			if got := sinkRecords(t, pool)["webhook"]; got.enabled || !sameFresh(got.seededFresh, &tc.fresh) {
				t.Fatalf("removed sink's record = %+v; want disabled, seeded_fresh %v", got, tc.fresh)
			}
			if tc.partial {
				return
			}
			// By the time the relay starts, a real account exists; the record
			// still carries the migration's fact.
			if _, err := pool.Exec(ctx, `INSERT INTO auth_core__user (email, name) VALUES ('later@example.com', 'Later')`); err != nil {
				t.Fatal(err)
			}
			otlp, webhook := &flakySink{name: "otlp"}, &flakySink{name: "webhook"}
			relay := newRelay(t, pool, otlp, func(c *AuditEventsConfig) { c.Sinks = []Sink{otlp, webhook} })
			if _, err := relay.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			got := sinkRecords(t, pool)
			for _, name := range []string{"otlp", "webhook"} {
				r := got[name]
				if !r.enabled || r.origin != "operator" || r.typ != name || !sameFresh(r.seededFresh, &tc.fresh) {
					t.Fatalf("environment sink %s = %+v; want an enabled operator %s record, seeded_fresh %v", name, r, name, tc.fresh)
				}
			}
			var stillFresh bool
			if err := pool.QueryRow(ctx, `SELECT elitea_runtime.is_fresh_install()`).Scan(&stillFresh); err != nil || stillFresh {
				t.Fatalf("is_fresh_install() with a real account = %v, %v; want false", stillFresh, err)
			}
		})
	}
}

// A sink dropped from the configuration while dead letters name it keeps its
// record, disabled, and loses its positions; configured again, it is enabled
// and starts at the head. "decode" gets a disabled internal record from the
// recorder alone, before any relay ran, and is never retired.
func TestSinkRecordsPruneKeepsTheRecordsDeadLettersName(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	recorder := DeadLetterRecorder{DB: pool}
	if err := recorder.RecordDeadLetters(ctx, DecodeSinkName, testEvents(1, 1), "undecodable", 1); err != nil {
		t.Fatal(err)
	}
	if got := sinkRecords(t, pool)[DecodeSinkName]; got.typ != "internal" || got.enabled {
		t.Fatalf("decode record = %+v; want a disabled internal record", got)
	}
	assertDeadLettersNameSinks(t, pool)

	otlp, webhook := &flakySink{name: "otlp"}, &flakySink{name: "webhook"}
	both := newRelay(t, pool, otlp, func(c *AuditEventsConfig) { c.Sinks = []Sink{otlp, webhook} })
	if _, err := both.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if err := recorder.RecordDeadLetters(ctx, "webhook", testEvents(1, 5), "receiver answered 400", 5); err != nil {
		t.Fatal(err)
	}
	both.Close()

	solo := newRelay(t, pool, otlp, nil)
	if _, err := solo.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	got := sinkRecords(t, pool)
	if r, ok := got["webhook"]; !ok || r.enabled {
		t.Fatalf("webhook record after removal = %+v (present %v); want kept and disabled", r, ok)
	}
	if r := got[DecodeSinkName]; r.typ != "internal" {
		t.Fatalf("decode record was retired: %+v", got)
	}
	// A late dead letter for the removed sink (a replica on the old
	// configuration) inserts nothing and does not enable the record again.
	if err := recorder.RecordDeadLetters(ctx, "webhook", testEvents(1, 9), "receiver answered 400", 5); err != nil {
		t.Fatal(err)
	}
	if r := sinkRecords(t, pool)["webhook"]; r.enabled {
		t.Fatalf("a dead letter enabled the removed sink's record again: %+v", r)
	}
	var positions int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id WHERE k.name = 'webhook'`).Scan(&positions); err != nil || positions != 0 {
		t.Fatalf("disabled webhook still has %d positions (%v)", positions, err)
	}
	assertDeadLettersNameSinks(t, pool)

	insertAudit(t, pool, 2, time.Hour) // history while the sink was away
	solo.Close()
	again := newRelay(t, pool, otlp, func(c *AuditEventsConfig) { c.Sinks = []Sink{otlp, webhook} })
	if _, err := again.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if r := sinkRecords(t, pool)["webhook"]; !r.enabled {
		t.Fatalf("webhook configured again is still disabled: %+v", r)
	}
	if refs := webhook.refs(); len(refs) != 0 {
		t.Fatalf("a sink configured again received history: %v", refs)
	}
}

// The prune's "does a dead letter name this sink" and its delete are not
// split by a dead letter in flight: a recorder holding the sink-records lock
// makes the prune wait, and the prune then sees the dead letter and keeps the
// record, disabled, instead of deleting it.
func TestSinkRecordsPruneWaitsForADeadLetterInFlight(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	otlp, webhook := &flakySink{name: "otlp"}, &flakySink{name: "webhook"}
	both := newRelay(t, pool, otlp, func(c *AuditEventsConfig) { c.Sinks = []Sink{otlp, webhook} })
	if _, err := both.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	both.Close()

	// A recorder mid-transaction: lock held, dead letter written, not committed.
	inflight, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inflight.Rollback(ctx) }()
	if _, err := inflight.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, sinkRecordsLockKey); err != nil {
		t.Fatal(err)
	}
	if _, err := inflight.Exec(ctx, insertDeadLetterSQL, "admin_audit:1", "evt-1", "webhook", "receiver answered 400", 5, "{}", StreamAdminAudit, nil); err != nil {
		t.Fatal(err)
	}

	solo := newRelay(t, pool, otlp, nil)
	done := make(chan error, 1)
	go func() {
		_, err := solo.Drain(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the prune ran while a dead letter was in flight (err %v)", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := inflight.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if r, ok := sinkRecords(t, pool)["webhook"]; !ok || r.enabled {
		t.Fatalf("webhook record = %+v (present %v); want kept and disabled", r, ok)
	}
	assertDeadLettersNameSinks(t, pool)
}
