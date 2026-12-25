package audit

// The centry.audit_events hash chain (shared migration 0206) against a real
// PostgreSQL built from the ledgered migration corpus (dbtest template,
// copied per test). Runs when ELITEA_TEST_DATABASE_URL is set; skips
// otherwise.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink/chainlinktest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	chainDatabaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	chainBootstrapSchema = "../infra/db/migrations/001_initial.sql"
)

var (
	// chainTemplate is the database the chain of the old form lives in: the
	// bootstrap schema and the migrations, before the switch to GUIDs. The
	// tests of the old chain (partition '0', the row forms v1 to v4, the
	// erasure and the re-anchor) are tests of history and stay on it; the
	// tests that close '0' do it by hand, as the switch does.
	chainTemplate string
	// convertedChainTemplate is the database after the switch: '0' is closed
	// with its closing event, and every new row goes to the chain of the nil
	// GUID or of its project.
	convertedChainTemplate string
	chainDBSeq             atomic.Uint64
)

func TestMain(m *testing.M) {
	databaseURL := testpg.DSN(os.Getenv(chainDatabaseURLEnv))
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
	bootstrap, err := os.ReadFile(chainBootstrapSchema)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read bootstrap schema: %v\n", err)
		cancel()
		os.Exit(1)
	}
	templateName, err := dbtest.EnsureTemplate(ctx, adminPool, dbtest.Spec{Files: platformmigrations.Files, Seed: string(bootstrap)})
	if err == nil {
		convertedChainTemplate, err = dbtest.EnsureTemplate(ctx, adminPool, dbtest.ConvertedSpec())
	}
	adminPool.Close()
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build audit template: %v\n", err)
		os.Exit(1)
	}
	chainTemplate = templateName
	os.Exit(m.Run())
}

// newChainPool is a database before the switch (see chainTemplate).
func newChainPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	return newPoolFrom(t, maxConns, chainTemplate)
}

// newConvertedChainPool is a database after the switch (see
// convertedChainTemplate).
func newConvertedChainPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	return newPoolFrom(t, maxConns, convertedChainTemplate)
}

func newPoolFrom(t *testing.T, maxConns int32, template string) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(chainDatabaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the audit chain integration tests", chainDatabaseURLEnv)
	}
	if template == "" {
		t.Fatal("TestMain did not build the audit template")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	databaseName := fmt.Sprintf("elitea_auditchain_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), chainDBSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, template, databaseName); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", chainDatabaseURLEnv, err)
	}
	config.ConnConfig.Database = databaseName
	config.MaxConns = maxConns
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

// verify runs VerifyChain the way the admin route does: one REPEATABLE READ,
// read-only transaction.
func verify(t *testing.T, pool *pgxpool.Pool, from, limit int64) ChainReport {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	report, err := VerifyChain(ctx, tx, from, limit)
	if err != nil {
		t.Fatalf("VerifyChain: %v", err)
	}
	return report
}

func insertRow(t *testing.T, pool *pgxpool.Pool, action string, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
INSERT INTO centry.audit_events (timestamp, event_type, action, duration_ms, is_error, user_email)
VALUES ($1, 'api', $2, 12.345, false, 'ä@example.com') RETURNING id`, at, action).Scan(&id); err != nil {
		t.Fatalf("insert %q: %v", action, err)
	}
	return id
}

func TestConcurrentWritersProduceAGapFreeChain(t *testing.T) {
	pool := newChainPool(t, 16)
	ctx := context.Background()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Four batching recorders (the request path, one per replica) and four
	// multi-row INSERT ... SELECT writers (the session relay's shape) at once.
	const (
		recorders       = 4
		eventsPerWriter = 50
		selectWriters   = 4
		rowsPerSelect   = 5
		selectsEach     = 10
	)
	var wg sync.WaitGroup
	for r := range recorders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recorder := NewPostgresRecorder(pool, quiet)
			for i := range eventsPerWriter {
				status, duration := int32(200), float64(i)/3
				recorder.Record(ctx, Event{EventType: "api", Action: fmt.Sprintf("POST /r%d/%d", r, i), StatusCode: &status, DurationMS: &duration})
			}
			if err := recorder.Close(ctx); err != nil {
				t.Errorf("recorder close: %v", err)
			}
			if recorder.Dropped() != 0 {
				t.Errorf("recorder dropped %d events", recorder.Dropped())
			}
		}()
	}
	for w := range selectWriters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range selectsEach {
				if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events (timestamp, event_type, action, is_error, entity_type, entity_name)
SELECT clock_timestamp() - make_interval(secs => n), 'session', 'session.start', false, 'browser_session', $1
  FROM generate_series(1, $2::int) AS n ORDER BY n`, fmt.Sprintf("writer=%d batch=%d", w, i), rowsPerSelect); err != nil {
					t.Errorf("insert select: %v", err)
				}
			}
		}()
	}
	wg.Wait()

	want := int64(recorders*eventsPerWriter + selectWriters*selectsEach*rowsPerSelect)
	var rows, distinct, lowest, highest int64
	if err := pool.QueryRow(ctx, `
SELECT count(*), count(DISTINCT l.partition_seq), min(l.partition_seq), max(l.partition_seq)
  FROM centry.audit_events e JOIN elitea_runtime.audit_events_chain l ON l.audit_id = e.id
 WHERE l.partition_key = '0'`).Scan(&rows, &distinct, &lowest, &highest); err != nil {
		t.Fatal(err)
	}
	if rows != want || distinct != want || lowest != 1 || highest != want {
		t.Fatalf("chain positions: %d rows, %d distinct, %d..%d; want %d gap-free from 1", rows, distinct, lowest, highest, want)
	}
	report := verify(t, pool, 0, 0)
	if report.Break != nil || report.Checked != want || report.HeadSeq != want || report.Truncated {
		t.Fatalf("report = %+v (break %+v); want %d checked, no break", report, report.Break, want)
	}
}

func TestTheHashIsChainHashOverTheCanonicalRowInAnySession(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	at := time.Date(2026, 10, 29, 9, 30, 15, 123456000, time.UTC)
	insertRow(t, pool, "GET /one", at)
	insertRow(t, pool, "GET /two", at.Add(time.Second))

	// The trigger hashed under the pool's session; read the canonical form
	// back under other float and time zone settings: it must not move.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET extra_float_digits = 3; SET TimeZone = 'Asia/Kolkata'`); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `
SELECT centry.audit_event_canonical(e, l.partition_key, l.partition_seq), l.prev_hash, l.hash
  FROM elitea_runtime.audit_events_chain l JOIN centry.audit_events e ON e.id = l.audit_id
 ORDER BY l.partition_seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	prev := securityaudit.ZeroHash
	n := 0
	for rows.Next() {
		var (
			canonical            string
			prevHash, storedHash []byte
		)
		if err := rows.Scan(&canonical, &prevHash, &storedHash); err != nil {
			t.Fatal(err)
		}
		if string(prevHash) != string(prev[:]) {
			t.Fatalf("row %d prev_hash is not the previous row's hash", n+1)
		}
		computed := securityaudit.ChainHash(prev, []byte(canonical))
		if string(computed[:]) != string(storedHash) {
			t.Fatalf("row %d: the stored hash is not ChainHash(prev, canonical); canonical %s", n+1, canonical)
		}
		if !strings.Contains(canonical, `"2026-10-29T09:30:15.123456Z"`) && n == 0 {
			t.Fatalf("canonical timestamp is not UTC with microseconds: %s", canonical)
		}
		prev = computed
		n++
	}
	if err := rows.Err(); err != nil || n != 2 {
		t.Fatalf("read %d rows: %v", n, err)
	}
}

func TestAMutatedRowFailsVerificationAtThatRow(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	now := time.Now().UTC()
	ids := make([]int64, 5)
	for i := range ids {
		ids[i] = insertRow(t, pool, fmt.Sprintf("POST /x/%d", i+1), now.Add(time.Duration(i)*time.Second))
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Checked != 5 {
		t.Fatalf("intact chain: %+v", report)
	}

	// A chained row is append-only.
	if _, err := pool.Exec(ctx, `UPDATE centry.audit_events SET action = 'POST /forged' WHERE id = $1`, ids[2]); err == nil ||
		!strings.Contains(err.Error(), "append-only") {
		t.Fatalf("UPDATE of a chained row: err = %v, want the append-only refusal", err)
	}
	// Someone with the table's owner rights gets past the guard.
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only;
UPDATE centry.audit_events SET action = 'POST /forged' WHERE id = `+fmt.Sprint(ids[2])+`;
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`); err != nil {
		t.Fatal(err)
	}
	report := verify(t, pool, 0, 0)
	if report.Break == nil || report.Break.PartitionSeq != 3 || report.Break.Seq != ids[2] ||
		!strings.Contains(report.Break.Reason, "hash does not match") || report.Checked != 2 {
		t.Fatalf("mutated row 3: report %+v, break %+v", report, report.Break)
	}

	// A deleted audit row leaves its link behind and is reported at its
	// position; a deleted link (the audit row and its link both gone) at the
	// gap; a deleted tail against the head.
	if _, err := pool.Exec(ctx, `DELETE FROM centry.audit_events WHERE id = $1`, ids[2]); err != nil {
		t.Fatal(err)
	}
	if report := verify(t, pool, 0, 0); report.Break == nil || report.Break.PartitionSeq != 3 ||
		report.Break.Seq != ids[2] || !strings.Contains(report.Break.Reason, "row missing") {
		t.Fatalf("deleted row 3: break %+v", report.Break)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.audit_events_chain WHERE audit_id = $1`, ids[2]); err != nil {
		t.Fatal(err)
	}
	if report := verify(t, pool, 0, 0); report.Break == nil || report.Break.PartitionSeq != 3 ||
		!strings.Contains(report.Break.Reason, "row missing") {
		t.Fatalf("deleted link 3: break %+v", report.Break)
	}
	if report := verify(t, pool, 4, 0); report.Break == nil || report.Break.PartitionSeq != 3 {
		t.Fatalf("from 4 with link 3 gone: break %+v", report.Break)
	}
	if _, err := pool.Exec(ctx, `
DELETE FROM centry.audit_events WHERE id = $1;`, ids[4]); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.audit_events_chain WHERE audit_id = $1`, ids[4]); err != nil {
		t.Fatal(err)
	}
	if report := verify(t, pool, 5, 0); report.Break == nil || report.Break.PartitionSeq != 5 ||
		!strings.Contains(report.Break.Reason, "the chain head is at partition_seq 5") {
		t.Fatalf("deleted tail: break %+v", report.Break)
	}
	// A link cannot be rewritten to match a forged row.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_events_chain SET hash = prev_hash WHERE audit_id = $1`, ids[0]); err == nil {
		t.Fatal("a chain link was updated")
	}
}

// pruneThrough deletes the chain prefix through seq and moves the anchor,
// the contract the scheduler's retention sweep keeps in one statement
// (services/elitea-scheduler/internal/auditretention, which is asserted
// against PostgreSQL there with this migration applied).
func pruneThrough(t *testing.T, pool *pgxpool.Pool, seq int64, moveAnchor bool) {
	t.Helper()
	statement := `
WITH links AS (
    DELETE FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq <= $1
    RETURNING audit_id
)
DELETE FROM centry.audit_events WHERE id IN (SELECT audit_id FROM links)`
	if moveAnchor {
		statement = `
WITH tip AS (
    SELECT partition_seq, hash FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq = $1
), links AS (
    DELETE FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq <= $1
    RETURNING audit_id
), anchor AS (
    UPDATE elitea_runtime.audit_events_chain_heads AS h
       SET pruned_seq = tip.partition_seq, pruned_hash = tip.hash, pruned_at = clock_timestamp()
      FROM tip WHERE h.partition_key = '0'
    RETURNING 1
)
DELETE FROM centry.audit_events WHERE id IN (SELECT audit_id FROM links)`
	}
	if _, err := pool.Exec(context.Background(), statement, seq); err != nil {
		t.Fatalf("prune through %d: %v", seq, err)
	}
}

func TestAPrunedChainStillVerifiesFromItsAnchor(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	now := time.Now().UTC()

	// A row from before the chain: counted, never checked.
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events DISABLE TRIGGER zz_audit_events_chain;
INSERT INTO centry.audit_events (timestamp, event_type, action) VALUES (now() - interval '1 year', 'api', 'GET /before');
ALTER TABLE centry.audit_events ENABLE TRIGGER zz_audit_events_chain`); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		insertRow(t, pool, fmt.Sprintf("POST /p/%d", i+1), now.Add(time.Duration(i)*time.Second))
	}
	pruneThrough(t, pool, 3, true)

	report := verify(t, pool, 0, 0)
	if report.Break != nil || report.From != 4 || report.Checked != 3 || report.PrunedThrough != 3 ||
		report.HeadSeq != 6 || report.Unchained != 1 {
		t.Fatalf("pruned chain: report %+v, break %+v", report, report.Break)
	}

	// Paged: two rows, then the rest from next_from.
	first := verify(t, pool, 0, 2)
	if first.Break != nil || !first.Truncated || first.NextFrom != 6 || first.Checked != 2 {
		t.Fatalf("first page: %+v", first)
	}
	if rest := verify(t, pool, first.NextFrom, 2); rest.Break != nil || rest.Truncated || rest.Checked != 1 {
		t.Fatalf("second page: %+v", rest)
	}

	// Without the anchor a prune reads as missing rows: what the anchor is for.
	pruneThrough(t, pool, 4, false)
	if report := verify(t, pool, 0, 0); report.Break == nil || report.Break.PartitionSeq != 4 {
		t.Fatalf("prune without the anchor: break %+v", report.Break)
	}
}

// recordRoleUse writes n rows through the recorder with every role-use field
// set, the shape of an administration-mode write.
func recordRoleUse(t *testing.T, pool *pgxpool.Pool, prefix string, n int) {
	t.Helper()
	ctx := context.Background()
	recorder := NewPostgresRecorder(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	missing := false
	for i := range n {
		status := int32(200)
		recorder.Record(ctx, Event{
			EventType: "api", Action: fmt.Sprintf("PUT %s/%d", prefix, i), StatusCode: &status,
			ActingRoles: []string{"admin", "llm_manager"}, CredentialKind: CredentialKindToken,
			ElevationID: "0192f0c1-7b6e-7c3a-8f00-000000000001", CentralOverride: true,
			ReasonCode: "incident", Reason: "INC-42", ReasonMissing: &missing, ElevationFlagged: true,
		})
	}
	if err := recorder.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if recorder.Dropped() != 0 {
		t.Fatalf("the recorder dropped %d events", recorder.Dropped())
	}
}

func canonicalOf(t *testing.T, pool *pgxpool.Pool, seq int64) string {
	t.Helper()
	var canonical string
	if err := pool.QueryRow(context.Background(), `
SELECT centry.audit_event_canonical(e, l.partition_key, l.partition_seq)
  FROM elitea_runtime.audit_events_chain l JOIN centry.audit_events e ON e.id = l.audit_id
 WHERE l.partition_key = '0' AND l.partition_seq = $1`, seq).Scan(&canonical); err != nil {
		t.Fatalf("canonical of position %d: %v", seq, err)
	}
	return canonical
}

// A fresh database: 0276 records form v2 at position 1 and 0336 form v3 at
// position 2 (the cut-overs are UNIQUE per position, and v2 has hashed no
// row yet), so the first row is hashed in v2 and every later one in v3,
// which keeps the role-use columns of v2.
func TestAFreshChainIsHashedInFormV3FromItsSecondPosition(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	for form, want := range map[int]int64{2: 1, 3: 2} {
		var from int64
		if err := pool.QueryRow(ctx, `
SELECT from_seq FROM elitea_runtime.audit_events_chain_forms WHERE partition_key = '0' AND form_version = $1`, form).Scan(&from); err != nil || from != want {
			t.Fatalf("form v%d cut-over on a fresh database: %d, %v; want %d", form, from, err, want)
		}
	}
	recordRoleUse(t, pool, "/fresh", 2)
	if c := canonicalOf(t, pool, 1); !strings.HasPrefix(c, `["elitea.audit_events.v2"`) {
		t.Fatalf("position 1 canonical = %s, want v2", c)
	}
	if c := canonicalOf(t, pool, 2); !strings.HasPrefix(c, `["elitea.audit_events.v3"`) || !strings.Contains(c, `"llm_manager"`) ||
		!strings.Contains(c, `"incident"`) || strings.Contains(c, "INC-42") {
		t.Fatalf("v3 canonical = %s", c)
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Checked != 2 {
		t.Fatalf("fresh chain: %+v (break %+v)", report, report.Break)
	}
}

// ADR-0058 E11.1b (issue 2709): the recorder writes no user_email. A row it
// writes after the migration stores NULL there, a SCIM caller's label lands
// in actor_label (which v3 hashes), and the chain verifies.
func TestARowRecordedAfterTheCutOverStoresNoEmail(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	recorder := NewPostgresRecorder(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	user := objectids.UserIDFromTestNumber(42)
	status := int32(200)
	recorder.Record(ctx, Event{EventType: "api", Action: "PUT /a", UserGUID: &user, StatusCode: &status})
	recorder.Record(ctx, Event{EventType: "api", Action: "POST /scim", ActorLabel: "scim:Entra ID", StatusCode: &status,
		CredentialKind: CredentialKindSCIM})
	if err := recorder.Close(ctx); err != nil {
		t.Fatal(err)
	}
	var withEmail, labelled int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE user_email IS NOT NULL), count(*) FILTER (WHERE actor_label = 'scim:Entra ID')
  FROM centry.audit_events`).Scan(&withEmail, &labelled); err != nil {
		t.Fatal(err)
	}
	if withEmail != 0 || labelled != 1 {
		t.Fatalf("rows with user_email %d (want 0), SCIM label in actor_label %d (want 1)", withEmail, labelled)
	}
	if c := canonicalOf(t, pool, 2); !strings.HasPrefix(c, `["elitea.audit_events.v3"`) || !strings.Contains(c, `"scim:Entra ID"`) {
		t.Fatalf("v3 canonical of the SCIM row = %s, want the label hashed", c)
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Checked != 2 {
		t.Fatalf("chain: %+v (break %+v)", report, report.Break)
	}
}

// ADR-0058 E11.1b: the v3 canonical text does not change whatever user_email
// and the seven columns no writer fills hold (the v3 form lists none of
// them), while the v1 text of the same row does change with the email.
func TestTheV3FormHashesNoEmailAndNoDeadColumn(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	id := insertRow(t, pool, "POST /form", time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	// The text each form gives the stored row at position 1.
	text := func(fn string) string {
		t.Helper()
		var c string
		if err := pool.QueryRow(ctx, `SELECT centry.`+fn+`(a, '0', 1) FROM centry.audit_events a WHERE a.id = $1`, id).Scan(&c); err != nil {
			t.Fatalf("%s: %v", fn, err)
		}
		return c
	}
	pastTheGuard(t, pool, `UPDATE centry.audit_events SET user_email = NULL, tool_name = NULL, model_name = NULL, input_tokens = NULL,
       output_tokens = NULL, llm_cost = NULL, token_source = NULL, cost_source = NULL WHERE id = $1`, id)
	v3Empty, v1Empty := text("audit_event_canonical_v3"), text("audit_event_canonical_v1")
	pastTheGuard(t, pool, `UPDATE centry.audit_events SET user_email = 'someone@example.com', tool_name = 'tool', model_name = 'model',
       input_tokens = 1, output_tokens = 2, llm_cost = 0.5, token_source = 'provider', cost_source = 'catalogue'
 WHERE id = $1`, id)
	v3Set, v1Set := text("audit_event_canonical_v3"), text("audit_event_canonical_v1")
	if v3Empty != v3Set {
		t.Fatalf("v3 text changed with the email or a dead column:\n%s\n%s", v3Empty, v3Set)
	}
	if strings.Contains(v3Set, "someone@example.com") || strings.Contains(v3Set, `"model"`) {
		t.Fatalf("v3 text holds the email or a dead column: %s", v3Set)
	}
	if v1Empty == v1Set || !strings.Contains(v1Set, "someone@example.com") {
		t.Fatalf("v1 text must still change with the email:\n%s\n%s", v1Empty, v1Set)
	}
}

// pastTheGuard runs one UPDATE with the append-only trigger off (table owner
// rights), as a tamper or a test fixture would.
func pastTheGuard(t *testing.T, pool *pgxpool.Pool, update string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := pool.Exec(ctx, `ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`); err != nil {
			t.Fatal(err)
		}
	}()
	if _, err := pool.Exec(ctx, update, args...); err != nil {
		t.Fatal(err)
	}
}

// ADR-0058 E11.1b: the email of a row chained in v1 (or v2) stays guarded
// until the erasure path of E11.1c; the email of a v3 row is outside its hash,
// so an UPDATE is accepted and the chain still verifies.
func TestTheEmailOfAV3RowIsWritableAndOfAV1RowIsNot(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	// Rows chained in v1: put back 0206's functions and drop the forms, as
	// TestAChainSpanningTheFormChangeVerifies does, then apply 0276 and 0336.
	chainFile, err := platformmigrations.Files.ReadFile("shared/0206_audit_events_chain.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(chainFile)); err != nil {
		t.Fatalf("re-apply 0206: %v", err)
	}
	if _, err := pool.Exec(ctx, `DROP TABLE elitea_runtime.audit_events_chain_forms`); err != nil {
		t.Fatal(err)
	}
	insertRow(t, pool, "POST /v1", time.Now().UTC())
	for _, file := range []string{"shared/0276_audit_events_chain_form_v2.sql", "shared/0336_audit_events_chain_form_v3.sql"} {
		body, err := platformmigrations.Files.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
	}
	// 0276 recorded v2 at 2 and no row was hashed in it, so 0336 puts v3 at 3.
	insertRow(t, pool, "POST /v2", time.Now().UTC())
	insertRow(t, pool, "POST /v3", time.Now().UTC())
	for seq, tag := range map[int64]string{1: "v1", 2: "v2", 3: "v3"} {
		if c := canonicalOf(t, pool, seq); !strings.HasPrefix(c, `["elitea.audit_events.`+tag+`"`) {
			t.Fatalf("position %d must be %s: %s", seq, tag, c)
		}
	}
	rowAt := func(seq int) string {
		return `(SELECT audit_id FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq = ` +
			strconv.Itoa(seq) + `)`
	}
	if _, err := pool.Exec(ctx, `UPDATE centry.audit_events SET user_email = NULL WHERE id = `+rowAt(1)); err == nil ||
		!strings.Contains(err.Error(), "append-only") {
		t.Fatalf("UPDATE of a v1 row's user_email: err = %v, want the append-only refusal", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE centry.audit_events SET user_email = NULL WHERE id = `+rowAt(3)); err != nil {
		t.Fatalf("UPDATE of a v3 row's user_email: %v", err)
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Checked != 3 {
		t.Fatalf("chain after blanking a v3 row's email: %+v (break %+v)", report, report.Break)
	}
}

// ADR-0059 R1.4b: the role-use columns move into the hash in canonical form
// v2 without rewriting a link. A database chained in v1 (rows from before
// 0268, and rows written between 0268 and 0276 that carry the columns
// outside their hash) gets shared 0276 applied; new rows are hashed in v2;
// the chain verifies across the cut-over; a change of acting_roles breaks a
// v2 row and leaves a v1 row verifying.
func TestAChainSpanningTheFormChangeVerifies(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()

	// The database as it was before 0276: the template applied it, so put
	// back 0206's functions (the file the runner applied) and drop what 0276
	// added.
	chainFile, err := platformmigrations.Files.ReadFile("shared/0206_audit_events_chain.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(chainFile)); err != nil {
		t.Fatalf("re-apply 0206: %v", err)
	}
	if _, err := pool.Exec(ctx, `
DROP TABLE elitea_runtime.audit_events_chain_forms;
DROP FUNCTION centry.audit_event_canonical_v1(centry.audit_events, text, bigint);
DROP FUNCTION centry.audit_event_canonical_v2(centry.audit_events, text, bigint)`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	insertRow(t, pool, "POST /before-role-use", now)
	recordRoleUse(t, pool, "/between", 3)
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Checked != 4 {
		t.Fatalf("v1 chain before 0276: %+v (break %+v)", report, report.Break)
	}
	v1Before := canonicalOf(t, pool, 2)

	// 0276 itself, the file the runner applies; twice, it is idempotent.
	formFile, err := platformmigrations.Files.ReadFile("shared/0276_audit_events_chain_form_v2.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := pool.Exec(ctx, string(formFile)); err != nil {
			t.Fatalf("apply 0276: %v", err)
		}
	}
	var from int64
	if err := pool.QueryRow(ctx, `
SELECT from_seq FROM elitea_runtime.audit_events_chain_forms WHERE partition_key = '0' AND form_version = 2`).Scan(&from); err != nil || from != 5 {
		t.Fatalf("form v2 cut-over: %d, %v; want the head's next position 5", from, err)
	}
	if c := canonicalOf(t, pool, 2); c != v1Before {
		t.Fatalf("0276 changed the canonical text of a v1 row:\n%s\n%s", v1Before, c)
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Checked != 4 {
		t.Fatalf("v1 chain after 0276: %+v (break %+v)", report, report.Break)
	}

	// New rows are hashed in v2; the chain verifies across the cut-over.
	recordRoleUse(t, pool, "/after", 2)
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Checked != 6 || report.HeadSeq != 6 {
		t.Fatalf("chain across the form change: %+v (break %+v)", report, report.Break)
	}
	if c := canonicalOf(t, pool, 4); !strings.HasPrefix(c, `["elitea.audit_events.v1"`) || strings.Contains(c, "llm_manager") {
		t.Fatalf("position 4 must stay v1 without the role-use columns: %s", c)
	}
	if c := canonicalOf(t, pool, 5); !strings.HasPrefix(c, `["elitea.audit_events.v2"`) || !strings.Contains(c, `["admin","llm_manager"]`) ||
		strings.Contains(c, "INC-42") {
		t.Fatalf("position 5 must be v2 with the role-use columns and no reason text: %s", c)
	}
	// Paged across the cut-over too.
	if first := verify(t, pool, 0, 4); first.Break != nil || first.NextFrom != 5 {
		t.Fatalf("first page: %+v", first)
	}
	if rest := verify(t, pool, 5, 0); rest.Break != nil || rest.Checked != 2 {
		t.Fatalf("from the cut-over: %+v (break %+v)", rest, rest.Break)
	}

	// A v1 row's role-use columns were never in its hash: the guard lets the
	// change through and the chain still verifies.
	if _, err := pool.Exec(ctx, `
UPDATE centry.audit_events SET acting_roles = '{super_admin}'
 WHERE id = (SELECT audit_id FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq = 3)`); err != nil {
		t.Fatalf("UPDATE of a v1 row's acting_roles: %v", err)
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Checked != 6 {
		t.Fatalf("chain after changing a v1 row's acting_roles: %+v (break %+v)", report, report.Break)
	}

	// A v2 row's role-use columns are guarded; its reason text is not hashed.
	v2Row := `(SELECT audit_id FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq = 6)`
	for _, set := range []string{"acting_roles = '{super_admin}'", "credential_kind = 'session'", "elevation_id = NULL",
		"central_override = false", "reason_code = 'other'", "reason_missing = true", "elevation_flagged = false"} {
		if _, err := pool.Exec(ctx, `UPDATE centry.audit_events SET `+set+` WHERE id = `+v2Row); err == nil ||
			!strings.Contains(err.Error(), "append-only") {
			t.Fatalf("UPDATE %s of a v2 row: err = %v, want the append-only refusal", set, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE centry.audit_events SET reason = 'erased' WHERE id = `+v2Row); err != nil {
		t.Fatalf("the reason text is outside the hash and stays erasable: %v", err)
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Checked != 6 {
		t.Fatalf("chain after erasing a v2 reason text: %+v (break %+v)", report, report.Break)
	}

	// Past the guard (table owner rights), a change of acting_roles on a v2
	// row breaks verification at that row.
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only;
UPDATE centry.audit_events SET acting_roles = '{super_admin}' WHERE id = `+v2Row+`;
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`); err != nil {
		t.Fatal(err)
	}
	report := verify(t, pool, 0, 0)
	if report.Break == nil || report.Break.PartitionSeq != 6 || !strings.Contains(report.Break.Reason, "hash does not match") ||
		report.Checked != 5 {
		t.Fatalf("tampered v2 row: report %+v, break %+v", report, report.Break)
	}

	// The cut-over itself is append-only: moving it would re-read rows in
	// the wrong form.
	for _, statement := range []string{
		`UPDATE elitea_runtime.audit_events_chain_forms SET from_seq = 100`,
		`DELETE FROM elitea_runtime.audit_events_chain_forms`,
	} {
		if _, err := pool.Exec(ctx, statement); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%s: err = %v, want the append-only refusal", statement, err)
		}
	}
}

// The helpers of this file for the scheduled chain verifier's test
// (chain_verifier_signal_postgres_integration_test.go, ADR-0058 E3.12, issue
// 2386). That test is in package audit_test: it imports securitysignal,
// which imports this package.
var (
	NewChainPoolForTest    = newChainPool
	InsertRowForTest       = insertRow
	InsertPersonRowForTest = insertPersonRow
	ChainV1RowsForTest     = chainV1Rows
	MapPersonForTest       = mapPerson
	AnaGUIDForTest         = anaGUID
	PastTheGuardForTest    = pastTheGuard
)

// The verifier resumes from a chain re-anchor (ADR-0058 E4.15b, issue
// 2665): after a planted break and a signed link the walk passes from the
// link and lists the acknowledged break; a second break after it still
// fails; a forged link, or one that names another sequence, fails.

func verifyWith(t *testing.T, pool *pgxpool.Pool, from int64, keys chainlink.KeySource) ChainReport {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	report, err := VerifyChainAcknowledging(ctx, tx, from, 0, keys)
	if err != nil {
		t.Fatalf("VerifyChainAcknowledging: %v", err)
	}
	return report
}

// forgeRow changes a chained row past its append-only guard.
func forgeRow(t *testing.T, pool *pgxpool.Pool, id int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only;
UPDATE centry.audit_events SET action = 'POST /forged' WHERE id = `+fmt.Sprint(id)+`;
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`); err != nil {
		t.Fatal(err)
	}
}

func TestTheVerifierResumesFromAReanchor(t *testing.T) {
	pool := newChainPool(t, 4)
	now := time.Now().UTC()
	ids := make([]int64, 10)
	for i := range ids {
		ids[i] = insertRow(t, pool, fmt.Sprintf("POST /x/%d", i+1), now.Add(time.Duration(i)*time.Second))
	}
	keys := chainlinktest.NewKeys(t)
	forgeRow(t, pool, ids[2]) // partition_seq 3
	if r := verifyWith(t, pool, 0, keys); r.Break == nil || r.Break.PartitionSeq != 3 {
		t.Fatalf("before the re-anchor: %+v", r)
	}

	// A link that names another sequence acknowledges nothing; a forged one
	// fails with its reason.
	keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamAdminAudit, Partition: "0",
		Break: chainlink.Position{Sequence: 4}, Ack: chainlink.Position{Sequence: 5}})
	if r := verifyWith(t, pool, 0, keys); r.Break == nil || r.Break.PartitionSeq != 3 || len(r.Acknowledged) != 0 {
		t.Fatalf("a link of another sequence: %+v", r)
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM elitea_runtime.audit_chain_links`); err != nil {
		t.Fatal(err)
	}
	keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamAdminAudit, Partition: "0",
		Break: chainlink.Position{Sequence: 3}, Ack: chainlink.Position{Sequence: 4}, Forge: true})
	if r := verifyWith(t, pool, 0, keys); r.Break == nil || r.Break.PartitionSeq != 3 ||
		!strings.Contains(r.Break.Reason, "does not verify") || len(r.Acknowledged) != 0 {
		t.Fatalf("a forged link: %+v", r.Break)
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM elitea_runtime.audit_chain_links`); err != nil {
		t.Fatal(err)
	}

	// A valid link: the walk passes from the acknowledged row and lists the
	// break; the rows from the break to it are not checked.
	link := keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamAdminAudit, Partition: "0",
		Break: chainlink.Position{Sequence: 3}, Ack: chainlink.Position{Sequence: 4}})
	r := verifyWith(t, pool, 0, keys)
	if r.Break != nil || r.Checked != 8 || len(r.Acknowledged) != 1 {
		t.Fatalf("after the re-anchor: %+v", r)
	}
	if a := r.Acknowledged[0]; a.LinkID != link || a.Break.Sequence != 3 || a.Acknowledged.Sequence != 4 || a.KeyID != keys.ID {
		t.Fatalf("acknowledged %+v", a)
	}
	// Without the key the link cannot be checked: the break stands.
	if r := verifyWith(t, pool, 0, nil); r.Break == nil || r.Break.PartitionSeq != 3 ||
		!strings.Contains(r.Break.Reason, "no checkpoint public key") {
		t.Fatalf("no key: %+v", r.Break)
	}
	// A walk that starts inside the acknowledged range starts after it.
	if r := verifyWith(t, pool, 4, keys); r.Break != nil || r.From != 5 || len(r.Acknowledged) != 1 {
		t.Fatalf("from inside the range: %+v", r)
	}

	// A second, unacknowledged break after the link still fails.
	forgeRow(t, pool, ids[7]) // partition_seq 8
	if r := verifyWith(t, pool, 0, keys); r.Break == nil || r.Break.PartitionSeq != 8 || len(r.Acknowledged) != 1 {
		t.Fatalf("a second break: %+v %+v", r, r.Break)
	}
}

// A missing range is acknowledged at the next stored row, the position the
// export's chain check recorded it at, by a link of a break the export
// recorded as a missing range only.
func TestAReanchoredMissingRangeVerifies(t *testing.T) {
	pool := newChainPool(t, 4)
	now := time.Now().UTC()
	ids := make([]int64, 6)
	for i := range ids {
		ids[i] = insertRow(t, pool, fmt.Sprintf("POST /y/%d", i+1), now.Add(time.Duration(i)*time.Second))
	}
	ctx := context.Background()
	for _, id := range ids[2:4] { // partition_seq 3 and 4
		if _, err := pool.Exec(ctx, `DELETE FROM centry.audit_events WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.audit_events_chain WHERE audit_id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	keys := chainlinktest.NewKeys(t)
	if r := verifyWith(t, pool, 0, keys); r.Break == nil || r.Break.PartitionSeq != 3 {
		t.Fatalf("the gap: %+v", r.Break)
	}
	// A link at the next stored row that the export did not record as a
	// missing range (a row there that did not verify) does not cover the gap.
	keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamAdminAudit, Partition: "0",
		Break: chainlink.Position{Sequence: 5}, Ack: chainlink.Position{Sequence: 5}})
	if r := verifyWith(t, pool, 0, keys); r.Break == nil || r.Break.PartitionSeq != 3 || len(r.Acknowledged) != 0 {
		t.Fatalf("a link of another break at the next row: %+v %+v", r, r.Break)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.audit_chain_links`); err != nil {
		t.Fatal(err)
	}
	keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamAdminAudit, Partition: "0",
		Break: chainlink.Position{Sequence: 5}, Ack: chainlink.Position{Sequence: 5}, Gap: true})
	if r := verifyWith(t, pool, 0, keys); r.Break != nil || len(r.Acknowledged) != 1 || r.Checked != 3 {
		t.Fatalf("after the re-anchor of the gap: %+v %+v", r, r.Break)
	}
}

// shared 0399 (ADR-0064 F.3): the recorder writes the fields of an agent's
// step; the chain hashes them in form v4 and verifies; a step of another
// kind alongside it writes with the statement that names no new column.
func TestTheRecorderWritesAnAgentsStepAndTheChainHashesIt(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	recorder := NewPostgresRecorder(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	user := objectids.UserIDFromTestNumber(7)
	status := int32(200)
	// A fresh database hashes positions 1 and 2 in v2 and v3 (0276 and 0336
	// each take one position when no row has been chained), and every later
	// row in v4.
	for _, action := range []string{"PUT /plain", "PUT /plain-2"} {
		recorder.Record(ctx, Event{EventType: "api", Action: action, UserGUID: &user, StatusCode: &status})
	}
	recorder.Record(ctx, Event{EventType: "api", Action: "PUT /agent", UserGUID: &user, StatusCode: &status,
		CredentialKind: CredentialKindMCP, Via: ViaMCP, MCPClient: "Example Client", Tool: "apply_plan",
		PlanID: "plan-1", ApprovalID: "approval-1", CriticalApply: CriticalApplyConsole,
		ConversationID: "c-1", TurnID: "t-1"})
	if err := recorder.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if recorder.Dropped() != 0 {
		t.Fatalf("the recorder dropped %d events", recorder.Dropped())
	}
	var kind, via, client, tool, plan, approval, critical, conversation, turn *string
	if err := pool.QueryRow(ctx, `
SELECT credential_kind, via, mcp_client, tool, plan_id, approval_id, critical_apply, conversation_id, turn_id
  FROM centry.audit_events WHERE action = 'PUT /agent'`).Scan(&kind, &via, &client, &tool, &plan, &approval, &critical, &conversation, &turn); err != nil {
		t.Fatal(err)
	}
	got := []string{*kind, *via, *client, *tool, *plan, *approval, *critical, *conversation, *turn}
	want := []string{"mcp", "mcp", "Example Client", "apply_plan", "plan-1", "approval-1", "console", "c-1", "t-1"}
	if !slices.Equal(got, want) {
		t.Fatalf("stored %v, want %v", got, want)
	}
	var nulls int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM centry.audit_events
 WHERE action LIKE 'PUT /plain%' AND via IS NULL AND mcp_client IS NULL AND tool IS NULL AND plan_id IS NULL
   AND approval_id IS NULL AND critical_apply IS NULL AND conversation_id IS NULL AND turn_id IS NULL`).Scan(&nulls); err != nil || nulls != 2 {
		t.Fatalf("a plain row has agentic values: %d, %v", nulls, err)
	}
	if c := canonicalOf(t, pool, 3); !strings.HasPrefix(c, `["elitea.audit_events.v4"`) || !strings.Contains(c, `"Example Client"`) ||
		!strings.Contains(c, `"apply_plan"`) {
		t.Fatalf("canonical of the agent's step = %s, want v4 with the fields", c)
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Checked != 3 {
		t.Fatalf("chain: %+v (break %+v)", report, report.Break)
	}
	// The trigger refuses a change of a field the row's form hashes.
	if _, err := pool.Exec(ctx, `UPDATE centry.audit_events SET tool = 'other' WHERE action = 'PUT /agent'`); err == nil ||
		!strings.Contains(err.Error(), "append-only") {
		t.Fatalf("UPDATE of tool: err = %v, want the append-only refusal", err)
	}
}
