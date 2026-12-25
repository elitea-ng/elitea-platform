package auditexport

// The audit export relays against a real PostgreSQL built from the ledgered
// migration corpus (dbtest template, copied per test). Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	databaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	bootstrapSchema = "../infra/db/migrations/001_initial.sql"
)

var (
	exportTemplate string
	// preSwitchExportTemplate is the catalog before the switch to GUIDs: the
	// admin audit chain '0' is open and holds only what a test writes. The
	// tests of that chain (its export, checkpoints, breaks and re-anchor) run
	// on it; on the converted catalog '0' is closed and the switch's two
	// events lead the chain of the nil GUID.
	preSwitchExportTemplate string
	exportDBSeq             atomic.Uint64
)

func TestMain(m *testing.M) {
	databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
	if databaseURL == "" {
		os.Exit(m.Run())
	}
	ctx, cancel := dbtest.BuildContext(context.Background())
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open admin pool: %v\n", err)
		cancel()
		os.Exit(1)
	}
	bootstrap, err := os.ReadFile(bootstrapSchema)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read bootstrap schema: %v\n", err)
		cancel()
		os.Exit(1)
	}
	templateName, err := dbtest.EnsureTemplate(ctx, adminPool, dbtest.ConvertedSpec())
	if err == nil {
		preSwitchExportTemplate, err = dbtest.EnsureTemplate(ctx, adminPool, dbtest.Spec{Files: platformmigrations.Files, Seed: string(bootstrap)})
	}
	adminPool.Close()
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build auditexport template: %v\n", err)
		os.Exit(1)
	}
	exportTemplate = templateName
	os.Exit(m.Run())
}

func newExportPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return newExportPoolFrom(t, exportTemplate)
}

// newPreSwitchExportPool is a database before the switch (see
// preSwitchExportTemplate).
func newPreSwitchExportPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newExportPoolFrom(t, preSwitchExportTemplate)
	retypeExportProjectColumns(t, pool)
	retypeWindowIDs(t, pool)
	return pool
}

// retypeExportProjectColumns gives the export tables the project columns of
// the relay of this release (GUIDs), on a catalog that was built before the
// switch: the tables are empty or hold no project, so the numbers go to NULL.
// The tests on such a catalog are about the admin audit chain and the
// positions, which do not name a project.
func retypeExportProjectColumns(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, c := range []struct{ table, column, from, to string }{
		{"audit_export_sinks", "project_id", "bigint", "uuid"},
		{"audit_export_sinks", "filter_projects", "bigint[]", "uuid[]"},
		{"audit_export_dead_letters", "project_id", "bigint", "uuid"},
		{"run_step_heads", "project_id", "bigint", "uuid"},
		{"security_signal_windows", "project_id", "bigint", "uuid"},
		{"security_signal_subjects", "user_id", "bigint", "uuid"},
	} {
		if c.table == "security_signal_windows" {
			// The checks of the number go with it.
			if _, err := pool.Exec(ctx, `
DO $$ DECLARE c record; BEGIN
  FOR c IN SELECT conname FROM pg_constraint WHERE conrelid = 'elitea_runtime.security_signal_windows'::regclass
              AND contype = 'c' AND pg_get_constraintdef(oid) ~ 'project_id (>|<|=)' LOOP
    EXECUTE format('ALTER TABLE elitea_runtime.security_signal_windows DROP CONSTRAINT %I', c.conname);
  END LOOP;
END $$`); err != nil {
				t.Fatalf("drop the number checks of the windows: %v", err)
			}
			// The platform window of a new row has no project: NULL.
			if _, err := pool.Exec(ctx, `ALTER TABLE elitea_runtime.security_signal_windows ALTER COLUMN project_id DROP NOT NULL`); err != nil {
				t.Fatalf("let the window project be empty: %v", err)
			}
		}
		if c.table == "security_signal_subjects" {
			// The check on the number goes, and no person has a surrogate yet.
			if _, err := pool.Exec(ctx, `ALTER TABLE elitea_runtime.security_signal_subjects DROP CONSTRAINT IF EXISTS security_signal_subjects_user_id_check`); err != nil {
				t.Fatalf("drop the number check of the subjects: %v", err)
			}
		}
		if c.table == "run_step_heads" {
			// The column has a check on the number, and no head is kept.
			if _, err := pool.Exec(ctx, `ALTER TABLE elitea_runtime.run_step_heads DROP CONSTRAINT IF EXISTS run_step_heads_project_id_check`); err != nil {
				t.Fatalf("drop the number check: %v", err)
			}
		}
		if _, err := pool.Exec(ctx, fmt.Sprintf(`
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'elitea_runtime' AND table_name = '%[1]s'
                AND column_name = '%[2]s' AND data_type = '%[3]s') THEN
    ALTER TABLE elitea_runtime.%[1]s ALTER COLUMN %[2]s TYPE %[4]s USING NULL;
  END IF;
END $$`, c.table, c.column, map[string]string{"bigint": "bigint", "bigint[]": "ARRAY"}[c.from], c.to)); err != nil {
			t.Fatalf("retype %s.%s: %v", c.table, c.column, err)
		}
	}
}

// retypeWindowIDs gives the windows and the references that name them the ids
// of this release (GUIDs): a window is read back by its id, and the number a
// catalog before the switch holds does not read as one. The tables of such a
// catalog are empty or hold nothing a test reads.
func retypeWindowIDs(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := pool.Exec(ctx, `
DO $$ DECLARE c record; BEGIN
  FOR c IN SELECT conrelid::regclass AS tbl, conname FROM pg_constraint
            WHERE contype = 'f' AND confrelid = 'elitea_runtime.security_signal_windows'::regclass LOOP
    EXECUTE format('ALTER TABLE %s DROP CONSTRAINT %I', c.tbl, c.conname);
  END LOOP;
  IF (SELECT data_type FROM information_schema.columns WHERE table_schema = 'elitea_runtime'
        AND table_name = 'security_signal_windows' AND column_name = 'id') = 'bigint' THEN
    ALTER TABLE elitea_runtime.security_signal_windows ALTER COLUMN id DROP DEFAULT;
    ALTER TABLE elitea_runtime.security_signal_windows ALTER COLUMN id TYPE uuid USING gen_random_uuid();
    ALTER TABLE elitea_runtime.security_signal_windows ALTER COLUMN id SET DEFAULT gen_random_uuid();
  END IF;
  IF (SELECT data_type FROM information_schema.columns WHERE table_schema = 'elitea_runtime'
        AND table_name = 'security_signal_references' AND column_name = 'window_id') = 'bigint' THEN
    ALTER TABLE elitea_runtime.security_signal_references ALTER COLUMN window_id TYPE uuid USING NULL;
  END IF;
END $$`); err != nil {
		t.Fatalf("retype the window ids: %v", err)
	}
}

// newExportPoolFrom copies one template database into an isolated database.
func newExportPoolFrom(t *testing.T, template string) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the audit export integration tests", databaseURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	databaseName := fmt.Sprintf("elitea_auditexport_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), exportDBSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, template, databaseName); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = databaseName
	config.MaxConns = 6
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		dropPool, dropErr := pgxpool.New(dropCtx, databaseURL)
		if dropErr != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{databaseName}.Sanitize()+" WITH (FORCE)")
	})
	return pool
}

// flakySink records every delivered event id and can be switched off.
type flakySink struct {
	name      string
	mu        sync.Mutex
	down      bool
	delivered []string
	chains    []*Chain
	details   []any
	actors    []Actor
	// seqs are the delivery_seq values of the delivered events, in order
	// (0 for an unstamped event); attempted those of every offered event,
	// delivered or not.
	seqs      []int64
	attempted map[string][]int64
	// refuse makes a Send fail, without delivering anything, when it
	// returns true for one of the events (a stall of one partition).
	refuse func(Event) bool
	// onSend runs before each delivery (tests that race the relay).
	onSend func()
}

func (f *flakySink) Name() string {
	if f.name == "" {
		return "test"
	}
	return f.name
}
func (f *flakySink) Send(_ context.Context, events []Event) error {
	if f.onSend != nil {
		f.onSend()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.attempted == nil {
		f.attempted = map[string][]int64{}
	}
	for _, e := range events {
		f.attempted[e.Ref()] = append(f.attempted[e.Ref()], seqOf(e))
	}
	if f.down {
		return errors.New("receiver down")
	}
	for _, e := range events {
		if f.refuse != nil && f.refuse(e) {
			return errors.New("receiver stalled for " + e.Ref())
		}
	}
	for _, e := range events {
		f.delivered = append(f.delivered, e.Ref())
		f.chains = append(f.chains, e.Chain)
		f.details = append(f.details, e.Details)
		f.actors = append(f.actors, e.Actor)
		f.seqs = append(f.seqs, seqOf(e))
	}
	return nil
}

func seqOf(e Event) int64 {
	if e.DeliverySeq == nil {
		return 0
	}
	return *e.DeliverySeq
}

// deliveries returns the delivered refs and their delivery_seq values.
func (f *flakySink) deliveries() ([]string, []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.delivered...), append([]int64(nil), f.seqs...)
}
func (f *flakySink) setDown(v bool) { f.mu.Lock(); f.down = v; f.mu.Unlock() }
func (f *flakySink) refs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.delivered...)
}

const insertAuditSQL = `
INSERT INTO centry.audit_events (timestamp, user_id, event_type, action, http_method, http_route, status_code, duration_ms, is_error)
VALUES (clock_timestamp() - make_interval(secs => $1), 7, 'api', 'GET /x', 'GET', '/x', 200, 1.5, false)
RETURNING id`

// insertAudit inserts n admin_audit rows and waits until a relay can read
// them (awaitExportable).
func insertAudit(t *testing.T, pool *pgxpool.Pool, n int, age time.Duration) []int64 {
	t.Helper()
	ids := insertAuditRows(t, pool, n, age)
	awaitExportable(t, pool)
	return ids
}

// insertAuditRows inserts n admin_audit rows and does not wait: only for a
// test that holds the commit-safe bound back on purpose (an open
// transaction of its own), where the wait could never end.
func insertAuditRows(t *testing.T, pool *pgxpool.Pool, n int, age time.Duration) []int64 {
	t.Helper()
	ids := make([]int64, 0, n)
	for i := 0; i < n; i++ {
		var id int64
		if err := pool.QueryRow(context.Background(), insertAuditSQL, age.Seconds()).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func ref(id int64) string { return fmt.Sprintf("admin_audit:%d", id) }

func cursor(t *testing.T, pool *pgxpool.Pool, sink string) position {
	t.Helper()
	var at position
	if err := pool.QueryRow(context.Background(),
		`SELECT c.last_txid, c.last_id FROM elitea_runtime.audit_export_cursors c
		   JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
		  WHERE c.stream = $1 AND k.name = $2 AND c.partition_key = ''`,
		StreamAdminAudit, sink).Scan(&at.txid, &at.id); err != nil {
		t.Fatal(err)
	}
	return at
}

func newRelay(t *testing.T, pool *pgxpool.Pool, sink Sink, tweak func(*AuditEventsConfig)) *AuditEventsRelay {
	t.Helper()
	cfg := AuditEventsConfig{Sinks: []Sink{sink}, BatchSize: 3, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if tweak != nil {
		tweak(&cfg)
	}
	relay, err := NewAuditEventsRelay(pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	return relay
}

// drainUntil drains until want events were settled in total. The relay reads
// only rows whose transaction is older than every running one, and a test
// database shares its cluster with other tests' transactions, so a row may
// wait a moment.
//
// It serves a relay with one sink only: the count is summed over the sinks,
// so with two it can return while one sink has everything and the other
// nothing. Use drainEach there.
func drainUntil(t *testing.T, relay *AuditEventsRelay, want int) int {
	t.Helper()
	if n := len(relay.cfg.Sinks); n > 1 {
		t.Fatalf("drainUntil sums what a pass settled over the sinks; use drainEach for a relay with %d sinks", n)
	}
	deadline := time.Now().Add(20 * time.Second)
	total := 0
	for {
		n, err := relay.Drain(context.Background())
		if err != nil {
			t.Fatalf("drain: %v", err)
		}
		total += n
		if total >= want || time.Now().After(deadline) {
			return total
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// recordSink is a test sink that counts the audit records it received.
type recordSink interface {
	Name() string
	records() int
}

// records counts the delivered events. The tests that drain a flakySink
// with drainEach sign no chain, so no link is among them.
func (f *flakySink) records() int { return len(f.refs()) }

// drainEach drains until EVERY sink has received want more audit records
// than it held at the call, and fails if they do not arrive in time.
//
// Each sink reads from its own position, and a row becomes readable only
// once no older transaction runs anywhere in the cluster (other packages'
// tests share it). That can change between two sinks' reads of one pass, so
// one sink may get a row a pass later than the other; a count summed over
// the sinks (drainUntil) cannot tell.
func drainEach(t *testing.T, relay *AuditEventsRelay, sinks []recordSink, want int) {
	t.Helper()
	start := make([]int, len(sinks))
	for i, s := range sinks {
		start[i] = s.records()
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := relay.Drain(context.Background()); err != nil {
			t.Fatalf("drain: %v", err)
		}
		done := true
		for i, s := range sinks {
			if s.records()-start[i] < want {
				done = false
			}
		}
		if done {
			return
		}
		if time.Now().After(deadline) {
			for i, s := range sinks {
				t.Logf("sink %s received %d of %d records", s.Name(), s.records()-start[i], want)
			}
			t.Fatalf("the records did not reach every sink")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestAuditEventsRelayStartsAtNewestRowAndDeliversNewOnes(t *testing.T) {
	pool := newPreSwitchExportPool(t)
	// A transaction open elsewhere, with an xid, holds the snapshot xmin
	// below the history rows. A start position taken from xmin alone would
	// then replay them; CI hit exactly this through other packages' tests.
	older, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// A failed assertion must not leave it open: the pool could not close.
	t.Cleanup(func() { _ = older.Rollback(context.Background()) })
	if _, err := older.Exec(context.Background(), `SELECT pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	insertAuditRows(t, pool, 5, time.Hour) // history before export was enabled; older is open, so no wait
	sink := &flakySink{}
	relay := newRelay(t, pool, sink, nil)

	if n, err := relay.Drain(context.Background()); err != nil || n != 0 {
		t.Fatalf("history must not be replayed by default: n=%d err=%v", n, err)
	}
	if err := older.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	fresh := insertAudit(t, pool, 7, 0)
	if n := drainUntil(t, relay, 7); n != 7 {
		t.Fatalf("drain = %d; want 7 in batches of 3", n)
	}
	if got := sink.refs(); len(got) != 7 || got[0] != ref(fresh[0]) || got[6] != ref(fresh[6]) {
		t.Fatalf("delivered = %v", got)
	}
	if cursor(t, pool, "test").id != fresh[6] {
		t.Fatalf("cursor = %+v, want id %d", cursor(t, pool, "test"), fresh[6])
	}
	// Shared 0206 chains every row; the export carries its links (#1499).
	sink.mu.Lock()
	for i, chain := range sink.chains {
		if chain == nil || chain.Partition != "0" || len(chain.Hash) != 64 ||
			(i > 0 && (chain.Sequence != sink.chains[i-1].Sequence+1 || chain.PrevHash != sink.chains[i-1].Hash)) {
			t.Errorf("event %d chain = %+v; want consecutive links in partition 0", i, chain)
		}
	}
	sink.mu.Unlock()
	if n, _ := relay.Drain(context.Background()); n != 0 {
		t.Fatal("exported the same rows twice")
	}
}

// ADR-0059 R1.4b: the role-use columns reach the export; NULL columns are
// omitted, {} stays an empty list, and the reason text never leaves the row.
func TestAuditEventsRelayExportsTheRoleUseFields(t *testing.T) {
	pool := newExportPool(t)
	sink := &flakySink{}
	relay := newRelay(t, pool, sink, nil)
	_, _ = relay.Drain(context.Background()) // creates the cursor at the table's end
	var full, none, absent int64
	if err := pool.QueryRow(context.Background(), `
INSERT INTO centry.audit_events (timestamp, user_id, event_type, action, is_error, acting_roles, elevation_id,
       credential_kind, central_override, reason_code, reason, reason_missing, elevation_flagged)
VALUES (clock_timestamp(), 7, 'api', 'PUT /a', false, '{admin,llm_manager}', '0192f0c1-7b6e-7c3a-8f00-000000000001',
       'session', true, 'incident', 'INC-42 the text', false, true)
RETURNING id`).Scan(&full); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(context.Background(), `
INSERT INTO centry.audit_events (timestamp, event_type, action, is_error, acting_roles, credential_kind, central_override)
VALUES (clock_timestamp(), 'api', 'POST /b', false, '{}', 'system', false) RETURNING id`).Scan(&none); err != nil {
		t.Fatal(err)
	}
	absent = insertAudit(t, pool, 1, 0)[0]
	if n := drainUntil(t, relay, 3); n != 3 {
		t.Fatalf("drain = %d, want 3", n)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	byRow := map[int64]AdminAuditDetails{}
	for _, d := range sink.details {
		details := d.(AdminAuditDetails)
		byRow[details.RowID] = details
		raw, _ := json.Marshal(details)
		if strings.Contains(string(raw), "INC-42") || strings.Contains(string(raw), `"reason"`) {
			t.Fatalf("the reason text was exported: %s", raw)
		}
	}
	got := byRow[full]
	if got.ActingRoles == nil || strings.Join(*got.ActingRoles, ",") != "admin,llm_manager" ||
		got.ElevationID != "0192f0c1-7b6e-7c3a-8f00-000000000001" || got.CredentialKind != "session" ||
		got.CentralOverride == nil || !*got.CentralOverride || got.ReasonCode != "incident" ||
		got.ReasonMissing == nil || *got.ReasonMissing || got.ElevationFlagged == nil || !*got.ElevationFlagged {
		t.Fatalf("full row details = %+v", got)
	}
	if got := byRow[none]; got.ActingRoles == nil || len(*got.ActingRoles) != 0 || got.CredentialKind != "system" {
		t.Fatalf("{} must export as an empty list: %+v", got)
	}
	if got := byRow[absent]; got.ActingRoles != nil || got.CredentialKind != "" || got.CentralOverride != nil ||
		got.ReasonMissing != nil || got.ElevationFlagged != nil {
		t.Fatalf("NULL columns must be omitted: %+v", got)
	}
}

// ADR-0058 E11.1a (#2481): actor.email is the account's current email, read
// when the event is exported, not the copy stored on the row. A deleted
// (erased) account exports no email; a row with no user keeps its actor
// label. Rows from before 0196 (export_txid 0) resolve the same way.
func TestAuditEventsRelayExportsTheCurrentEmailOfTheActor(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	account := func(email string) objectids.UserID {
		t.Helper()
		var id objectids.UserID
		if err := pool.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1) RETURNING id`,
			email).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	live, gone := account("live.current@example.com"), account("gone@example.com")
	insert := func(userID any, stored string) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `
INSERT INTO centry.audit_events (timestamp, user_guid, user_email, event_type, action, is_error)
VALUES (clock_timestamp(), $1, $2, 'api', 'PUT /x', false) RETURNING id`, userID, stored).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// The stored column differs from the account for every user row.
	liveLegacy := insert(live, "live.stale@example.com")
	liveRow := insert(live, "live.stale@example.com")
	goneRow := insert(gone, "gone@example.com")
	labelRow := insert(nil, "scim:directory-sync")
	if _, err := pool.Exec(ctx, `UPDATE centry.audit_events SET export_txid = 0 WHERE id = $1`, liveLegacy); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM public.auth_core__user WHERE id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	awaitExportable(t, pool)

	sink := &flakySink{}
	relay := newRelay(t, pool, sink, func(c *AuditEventsConfig) { c.FromBeginning = true })
	want := map[string]Actor{
		ref(liveLegacy): {Type: "user", ID: live.String(), Email: "live.current@example.com"},
		ref(liveRow):    {Type: "user", ID: live.String(), Email: "live.current@example.com"},
		ref(goneRow):    {Type: "user", ID: gone.String()},
		ref(labelRow):   {Type: "unknown", ID: "unknown", Email: "scim:directory-sync"},
	}
	deadline := time.Now().Add(20 * time.Second)
	got := map[string]Actor{}
	for len(got) < len(want) && time.Now().Before(deadline) {
		if _, err := relay.Drain(ctx); err != nil {
			t.Fatalf("drain: %v", err)
		}
		sink.mu.Lock()
		for i, delivered := range sink.delivered {
			if _, ours := want[delivered]; ours {
				got[delivered] = sink.actors[i]
			}
		}
		sink.mu.Unlock()
		time.Sleep(50 * time.Millisecond)
	}
	for row, actor := range want {
		if g := got[row]; g.Type != actor.Type || g.ID != actor.ID || g.Email != actor.Email {
			t.Errorf("%s actor = %+v, want %+v", row, got[row], actor)
		}
	}
}

// switchEvents counts the admin audit events a converted catalogue starts
// with: the switch's closing and opening events of the chain.
func switchEvents(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM centry.audit_events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAuditEventsRelayFromBeginningReplaysHistory(t *testing.T) {
	pool := newExportPool(t)
	history := switchEvents(t, pool)
	insertAudit(t, pool, 4, time.Hour)
	// Rows from before migration 0196 carry export_txid 0.
	legacy := insertAudit(t, pool, 2, time.Hour)
	if _, err := pool.Exec(context.Background(), `UPDATE centry.audit_events SET export_txid = 0 WHERE id = ANY($1)`, legacy); err != nil {
		t.Fatal(err)
	}
	sink := &flakySink{}
	relay := newRelay(t, pool, sink, func(c *AuditEventsConfig) { c.FromBeginning = true })
	if n := drainUntil(t, relay, 6+history); n != 6+history {
		t.Fatalf("drain = %d, want the 6 rows and the %d of the switch", n, history)
	}
	if got := sink.refs(); got[0] != ref(legacy[0]) || got[1] != ref(legacy[1]) {
		t.Fatalf("delivered = %v; rows from before 0196 come first", got)
	}
}

func TestAuditEventsRelayLosesNothingAcrossAReceiverOutage(t *testing.T) {
	pool := newExportPool(t)
	sink := &flakySink{}
	relay := newRelay(t, pool, sink, nil)
	_, _ = relay.Drain(context.Background()) // creates the cursor at the table's end
	start := cursor(t, pool, "test")
	ids := insertAudit(t, pool, 8, 0)

	sink.setDown(true)
	failed := false
	deadline := time.Now().Add(20 * time.Second)
	for !failed && time.Now().Before(deadline) {
		_, err := relay.Drain(context.Background())
		failed = err != nil
		time.Sleep(20 * time.Millisecond)
	}
	if !failed {
		t.Fatal("drain never reported the receiver outage")
	}
	_, _ = relay.Drain(context.Background())
	if cursor(t, pool, "test") != start {
		t.Fatal("the cursor advanced past undelivered rows")
	}
	more := insertAudit(t, pool, 2, 0)

	sink.setDown(false)
	if n := drainUntil(t, relay, 10); n != 10 {
		t.Fatalf("after restore: n=%d; want all 10", n)
	}
	seen := map[string]int{}
	for _, r := range sink.refs() {
		seen[r]++
	}
	for _, id := range append(ids, more...) {
		if seen[ref(id)] != 1 {
			t.Fatalf("row %d delivered %d times", id, seen[ref(id)])
		}
	}
}

// TestAuditEventsRelayNeverSkipsALateCommittingRow is the reason for
// export_txid: a row whose transaction is still open when a later row
// commits must not be passed by the cursor.
func TestAuditEventsRelayNeverSkipsALateCommittingRow(t *testing.T) {
	pool := newExportPool(t)
	sink := &flakySink{}
	relay := newRelay(t, pool, sink, nil)
	_, _ = relay.Drain(context.Background())

	slow, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = slow.Rollback(context.Background()) }()
	// Since shared 0206 every chained insert takes the chain head lock, so a
	// chained row can no longer be passed by a later one: the later writer
	// waits. An unchained writer (the trigger off for its session) still can,
	// and the cursor must hold for it too.
	if _, err := slow.Exec(context.Background(), `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	var lateID int64
	if err := slow.QueryRow(context.Background(), insertAuditSQL, 0.0).Scan(&lateID); err != nil {
		t.Fatal(err)
	}
	early := insertAuditRows(t, pool, 2, 0) // higher ids, committed first; slow is open, so no wait

	if n, err := relay.Drain(context.Background()); err != nil || n != 0 {
		t.Fatalf("n=%d err=%v; nothing may pass a transaction that is still open", n, err)
	}
	if err := slow.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := drainUntil(t, relay, 3); n != 3 {
		t.Fatalf("drain = %d, want 3", n)
	}
	got := sink.refs()
	want := []string{ref(lateID), ref(early[0]), ref(early[1])}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("delivered = %v, want %v (in commit order)", got, want)
	}
}

func TestAuditEventsRelayGivesEachSinkItsOwnPosition(t *testing.T) {
	pool := newExportPool(t)
	healthy := &flakySink{name: "otlp"}
	failing := &flakySink{name: "webhook", down: true}
	relay := newRelay(t, pool, healthy, func(c *AuditEventsConfig) { c.Sinks = []Sink{healthy, failing} })
	_, _ = relay.Drain(context.Background())

	var ids []int64
	for pass := 0; pass < 4; pass++ {
		ids = append(ids, insertAudit(t, pool, 4, 0)...)
		deadline := time.Now().Add(20 * time.Second)
		for len(healthy.refs()) < len(ids) && time.Now().Before(deadline) {
			_, _ = relay.Drain(context.Background()) // the failing sink makes it report an error
			time.Sleep(20 * time.Millisecond)
		}
	}
	if _, err := relay.Drain(context.Background()); err == nil {
		t.Fatal("drain reported success while one sink was down")
	}
	counts := map[string]int{}
	for _, r := range healthy.refs() {
		counts[r]++
	}
	for _, id := range ids {
		if counts[ref(id)] != 1 {
			t.Fatalf("healthy sink received row %d %d times across the passes, want once", id, counts[ref(id)])
		}
	}
	if len(failing.refs()) != 0 {
		t.Fatal("the failing sink accepted nothing")
	}

	failing.setDown(false)
	_, _ = relay.Drain(context.Background())
	if got := failing.refs(); len(got) != len(ids) || got[0] != ref(ids[0]) {
		t.Fatalf("failing sink resumed with %v, want all %d rows from its own position", got, len(ids))
	}
	if len(healthy.refs()) != len(ids) {
		t.Fatal("the recovered sink's catch-up resent rows to the healthy sink")
	}

	// A sink dropped from the configuration loses its record and, through
	// the cascade, its position, so it no longer holds the retention sweep
	// back.
	solo := newRelay(t, pool, healthy, nil)
	relay.Close() // releases the relay lock at once, so solo's pass runs
	if _, err := solo.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(context.Background(), `
SELECT (SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE name = 'webhook')
     + (SELECT count(*) FROM elitea_runtime.audit_export_cursors c
          LEFT JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
         WHERE k.id IS NULL OR k.name = 'webhook')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("removed sink's record and position rows = %d, %v", n, err)
	}
}

func TestAuditEventsRelayRefusesAnAdvanceWhenTheCursorMoved(t *testing.T) {
	pool := newExportPool(t)
	sink := &flakySink{}
	relay := newRelay(t, pool, sink, nil)
	_, _ = relay.Drain(context.Background())
	insertAudit(t, pool, 2, 0)
	// Another replica advances the cursor while this one is sending.
	sink.onSend = func() {
		if _, err := pool.Exec(context.Background(),
			`UPDATE elitea_runtime.audit_export_cursors SET last_id = last_id + 1000 WHERE stream = $1`, StreamAdminAudit); err != nil {
			t.Error(err)
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		_, err := relay.Drain(context.Background())
		if errors.Is(err, ErrCursorMoved) {
			return
		}
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("err = %v; want ErrCursorMoved", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestAuditEventsRelayHoldsNoTransactionWhileSending(t *testing.T) {
	pool := newExportPool(t)
	var open int
	sink := &flakySink{}
	sink.onSend = func() {
		if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM pg_stat_activity
 WHERE datname = current_database() AND pid <> pg_backend_pid() AND state LIKE 'idle in transaction%'`).Scan(&open); err != nil {
			t.Error(err)
		}
	}
	relay := newRelay(t, pool, sink, nil)
	_, _ = relay.Drain(context.Background())
	insertAudit(t, pool, 1, 0)
	if n := drainUntil(t, relay, 1); n != 1 {
		t.Fatalf("drain = %d", n)
	}
	if open != 0 {
		t.Fatalf("%d sessions idle in transaction during the send", open)
	}
}

func TestTwoRelaysNeverExportTheSameRowConcurrently(t *testing.T) {
	pool := newExportPool(t)
	sink := &flakySink{}
	a, b := newRelay(t, pool, sink, nil), newRelay(t, pool, sink, nil)
	_, _ = a.Drain(context.Background())
	ids := insertAudit(t, pool, 30, 0)
	var wg sync.WaitGroup
	for _, relay := range []*AuditEventsRelay{a, b, a, b} {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = relay.Drain(context.Background()) }()
	}
	wg.Wait()
	drainUntil(t, a, 30-len(sink.refs()))
	counts := map[string]int{}
	for _, r := range sink.refs() {
		counts[r]++
	}
	for _, id := range ids {
		if counts[ref(id)] != 1 {
			t.Fatalf("row %d delivered %d times", id, counts[ref(id)])
		}
	}
	// delivery_seq is gap-free per sink across the two relays: 1..30, each
	// once, and the sink's counter is the highest value sent.
	_, seqs := sink.deliveries()
	assertConsecutive(t, seqs, 1)
	if got := sinkCounter(t, pool, sink.Name()); got != int64(len(seqs)) {
		t.Fatalf("counter = %d, want %d", got, len(seqs))
	}
	// b never got the lock while a held it; once a lets go, b takes over.
	a.Close()
	more := insertAudit(t, pool, 1, 0)
	if n := drainUntil(t, b, 1); n != 1 || sink.refs()[len(sink.refs())-1] != ref(more[0]) {
		t.Fatalf("b did not take over: n=%d", n)
	}
	// b continues the counter: no value is reused across the handover.
	_, seqs = sink.deliveries()
	assertConsecutive(t, seqs, 1)
}

func TestSecurityAuditRowStaysPendingUntilTheSinkAccepts(t *testing.T) {
	pool := newExportPool(t)
	appender, err := securityaudit.NewPostgresAppender("elitea-main/integration")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
			return appender.Append(context.Background(), tx, securityaudit.SecurityEvent{
				Type: securityaudit.TypeGrantChanged, TenantProjectID: 42, Action: "grant.revoke", PrincipalRef: "user:00000000-0000-0000-0000-000000000007",
			})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sink := &flakySink{down: true}
	relay, err := securityaudit.NewRelay(pool, securityaudit.RelayConfig{
		BacklogAlertThreshold: 100, Exporter: SecurityExporter{Sink: sink, DeadLetters: DeadLetterRecorder{DB: pool}}, BatchSize: 2,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := relay.Drain(context.Background()); err == nil {
		t.Fatal("relay reported success while the sink was down")
	}
	pending := func() int64 {
		var n int64
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE exported_at IS NULL`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if pending() != 3 {
		t.Fatalf("pending = %d; the relay acknowledged undelivered rows", pending())
	}

	metrics := NewMetrics()
	if err := (Monitor{DB: pool, Metrics: metrics, Security: true}).Observe(context.Background()); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	_ = metrics.WriteText(&text)
	if !strings.Contains(text.String(), `elitea_audit_export_backlog{stream="security_audit"} 3`) {
		t.Fatalf("backlog metric:\n%s", text.String())
	}

	sink.setDown(false)
	stats, err := relay.Drain(context.Background())
	if err != nil || stats.Exported != 3 || pending() != 0 {
		t.Fatalf("after restore: %+v err=%v pending=%d", stats, err, pending())
	}
	if refs := sink.refs(); len(refs) != 3 || refs[0][:15] != "security_audit:" {
		t.Fatalf("delivered = %v", refs)
	}
}

func TestAuditEventsBacklogCountsFromTheSlowestSink(t *testing.T) {
	pool := newExportPool(t)
	history := switchEvents(t, pool)
	metrics := NewMetrics()
	monitor := Monitor{DB: pool, Metrics: metrics}
	backlog := func() string {
		if err := monitor.Observe(context.Background()); err != nil {
			t.Fatal(err)
		}
		var text strings.Builder
		_ = metrics.WriteText(&text)
		for _, line := range strings.Split(text.String(), "\n") {
			if strings.HasPrefix(line, `elitea_audit_export_backlog{stream="admin_audit"}`) {
				return strings.TrimSpace(strings.TrimPrefix(line, `elitea_audit_export_backlog{stream="admin_audit"}`))
			}
		}
		return ""
	}
	insertAudit(t, pool, 3, time.Hour)
	if got := backlog(); got != "0" {
		t.Fatalf("backlog before the relay made its positions = %s, want 0", got)
	}
	fast, slow := &flakySink{name: "otlp"}, &flakySink{name: "webhook", down: true}
	relay := newRelay(t, pool, fast, func(c *AuditEventsConfig) { c.Sinks = []Sink{fast, slow}; c.FromBeginning = true })
	_, _ = relay.Drain(context.Background())
	if got, want := backlog(), strconv.Itoa(3+history); got != want {
		t.Fatalf("backlog = %s, want the slow sink's %s (3 rows and the %d of the switch)", got, want, history)
	}
}

func TestDeadLetterRecorderIsIdempotent(t *testing.T) {
	pool := newExportPool(t)
	events := testEvents(2, 1)
	recorder := DeadLetterRecorder{DB: pool}
	for i := 1; i <= 2; i++ {
		if err := recorder.RecordDeadLetters(context.Background(), "webhook", events, "receiver answered 400", 4+i); err != nil {
			t.Fatal(err)
		}
	}
	var n, attempts int64
	if err := pool.QueryRow(context.Background(), `SELECT count(*), max(attempts) FROM elitea_runtime.audit_export_dead_letters`).Scan(&n, &attempts); err != nil {
		t.Fatal(err)
	}
	if n != 2 || attempts != 6 {
		t.Fatalf("rows=%d attempts=%d; one row per event and sink, latest attempt count", n, attempts)
	}
}

const insertRunStepSQL = `
INSERT INTO elitea_runtime.run_steps (run_id, seq, step_id, generation, project_id, kind, actor, started_at, ended_at,
                                      inputs_digest, inputs_size, inputs_original_size, inputs_media_type, inputs_object_key,
                                      prev_hash, hash)
VALUES ('run-x', $1, gen_random_uuid(), 1, 3, 'tool_call', 'user:00000000-0000-0000-0000-000000000007', clock_timestamp(), clock_timestamp(),
        decode(repeat('ab', 32), 'hex'), 4, 4, 'application/json', '3/runs/run-x/s/inputs',
        decode(repeat('00', 32), 'hex'), decode(repeat('11', 32), 'hex'))
RETURNING id`

// The run_steps stream has its own position, exports digests and refs
// (never content), and reports its backlog under its own stream label.
func TestRunStepsRelayExportsStepRecordsOnItsOwnStream(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	var ids []int64
	for seq := 1; seq <= 4; seq++ {
		var id int64
		if err := pool.QueryRow(ctx, insertRunStepSQL, seq).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	insertAudit(t, pool, 2, 0)

	metrics := NewMetrics()
	monitor := Monitor{DB: pool, Metrics: metrics}
	sink := &flakySink{}
	cfg := AuditEventsConfig{Sinks: []Sink{sink}, BatchSize: 3, FromBeginning: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	relay, err := NewRunStepsRelay(pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	backlog := func() string {
		if err := monitor.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		var text strings.Builder
		_ = metrics.WriteText(&text)
		for _, line := range strings.Split(text.String(), "\n") {
			if strings.HasPrefix(line, `elitea_audit_export_backlog{stream="run_steps"}`) {
				return strings.TrimSpace(strings.TrimPrefix(line, `elitea_audit_export_backlog{stream="run_steps"}`))
			}
		}
		return ""
	}
	sink.setDown(true)
	_, _ = relay.Drain(ctx)
	if got := backlog(); got != "4" {
		t.Fatalf("run_steps backlog = %q, want 4", got)
	}
	sink.setDown(false)
	if n := drainUntil(t, relay, 4); n != 4 {
		t.Fatalf("drain = %d, want 4", n)
	}
	refs := sink.refs()
	if len(refs) != 4 || refs[0] != fmt.Sprintf("run_step:%d", ids[0]) || refs[3] != fmt.Sprintf("run_step:%d", ids[3]) {
		t.Fatalf("delivered = %v (the admin_audit rows belong to another stream)", refs)
	}
	var stream string
	if err := pool.QueryRow(ctx, `SELECT stream FROM elitea_runtime.audit_export_cursors WHERE last_id = $1`, ids[3]).Scan(&stream); err != nil || stream != StreamRunSteps {
		t.Fatalf("cursor stream = %q %v", stream, err)
	}
	if got := backlog(); got != "0" {
		t.Fatalf("run_steps backlog after the drain = %q", got)
	}
}
