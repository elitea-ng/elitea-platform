package securitysignal

// The signal ledger (shared migration 0294, issue #2326) against a real
// PostgreSQL built from the ledgered migration corpus (dbtest template,
// copied per test). Runs when ELITEA_TEST_DATABASE_URL is set; skips
// otherwise.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

const (
	ledgerDatabaseURLEnv = "ELITEA_TEST_DATABASE_URL"
)

var (
	ledgerTemplate string
	ledgerDBSeq    atomic.Uint64
)

func TestMain(m *testing.M) {
	databaseURL := testpg.DSN(os.Getenv(ledgerDatabaseURLEnv))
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
	templateName, err := dbtest.EnsureTemplate(ctx, adminPool, dbtest.ConvertedSpec())
	adminPool.Close()
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build signal ledger template: %v\n", err)
		os.Exit(1)
	}
	ledgerTemplate = templateName
	os.Exit(m.Run())
}

func newLedgerPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(ledgerDatabaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the signal ledger integration tests", ledgerDatabaseURLEnv)
	}
	if ledgerTemplate == "" {
		t.Fatal("TestMain did not build the signal ledger template")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	databaseName := fmt.Sprintf("elitea_signals_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), ledgerDBSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, ledgerTemplate, databaseName); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", ledgerDatabaseURLEnv, err)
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
	if _, err := pool.Exec(ctx, `INSERT INTO elitea_runtime.security_signal_subjects (user_id, surrogate) VALUES ($1, $2)`,
		objectids.UserIDFromTestNumber(uint64(testSubjectUserID)), testSurrogate); err != nil {
		t.Fatalf("issue the test surrogate: %v", err)
	}
	return pool
}

// testSurrogate is the subject of testEntry; newLedgerPool issues it to
// testSubjectUserID.
const (
	testSurrogate     = "5e0d3c1a-9f2b-4c7e-a1d8-3b6f2e9c0a47"
	testSubjectUserID = int64(1)
)

// testEntry is a valid entry of one project.
func testEntry(projectID int64, n int) Entry {
	typ, disposition := "access.authz_denied", DispositionRejected
	if projectID == 0 {
		typ, disposition = "platform.sink_changed", DispositionObserved
	}
	category, _, _ := strings.Cut(typ, ".")
	return Entry{
		EventID:   uuid.NewString(),
		Time:      time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Millisecond),
		ProjectID: objectids.ProjectIDFromTestNumber(uint64(projectID)),
		Actor:     Actor{Type: "user", ID: testSurrogate, Role: "subject"},
		Target:    &Target{Type: "application", ID: objectids.ApplicationIDFromTestNumber(42).String(), ReleaseID: "8"},
		Correlation: &Correlation{
			CorrelationID: fmt.Sprintf("exec-%d", n), ConversationID: uuid.NewString(),
		},
		ClientKeyDigest: "k1:" + strings.Repeat("0123456789abcdef", 4),
		ClientKey:       "203.0.113.7",
		Signal: Signal{
			Type: typ, TaxonomyVersion: TaxonomyVersion, Category: category,
			Severity: SeverityLow, DefaultSeverity: SeverityLow, Disposition: disposition,
			Attribution: "resolved", Origin: "server", Labels: []string{fmt.Sprintf("n:%d", n)},
		},
	}
}

// appendMany appends n entries of one project, batch rows per transaction.
func appendMany(t *testing.T, pool *pgxpool.Pool, projectID int64, n, batch int) []Row {
	t.Helper()
	ctx := context.Background()
	appender := NewAppender(nil)
	var out []Row
	for start := 0; start < n; start += batch {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			for i := start; i < min(start+batch, n); i++ {
				row, err := appender.Append(ctx, tx, testEntry(projectID, i))
				if err != nil {
					return err
				}
				out = append(out, row)
			}
			return nil
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	return out
}

func verifyEpoch(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64) Report {
	partition = part(partition)
	t.Helper()
	ctx := context.Background()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	report, err := VerifyEpoch(ctx, tx, partition, epoch, nil)
	if err != nil {
		t.Fatalf("VerifyEpoch: %v", err)
	}
	return report
}

// asSuperuser runs sql with every trigger off, as an attacker holding the
// database superuser would.
func asSuperuser(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sql, args...)
		return err
	}); err != nil {
		t.Fatalf("superuser statement: %v", err)
	}
}

// rotateEpoch moves a partition to its next epoch with no link, as a
// rotation before E0.7b did, and records the partition's link cutover above
// it as shared 0306 would have for a partition upgraded then (with the
// triggers off: the cutover table is frozen).
func rotateEpoch(t *testing.T, pool *pgxpool.Pool, partition string) {
	partition = part(partition)
	t.Helper()
	// The cutover table is frozen and its partition check names project
	// numbers only: a chain by GUID starts with links and has no cutover. A
	// test that proves the cutover rule on a GUID partition lifts the check
	// in its own catalog; the rule the verifier reads is the same.
	asSuperuser(t, pool, `ALTER TABLE elitea_runtime.security_signal_link_cutover DROP CONSTRAINT IF EXISTS security_signal_link_cutover_partition_check`)
	asSuperuser(t, pool, `
INSERT INTO elitea_runtime.security_signal_link_cutover (partition, first_linked_epoch)
SELECT partition, epoch + 2 FROM elitea_runtime.security_signal_heads WHERE partition = $1
ON CONFLICT (partition) DO UPDATE SET first_linked_epoch = EXCLUDED.first_linked_epoch`, partition)
	if _, err := pool.Exec(context.Background(), `
UPDATE elitea_runtime.security_signal_heads
   SET epoch = epoch + 1, last_seq = 0, last_hash = decode(repeat('00', 32), 'hex')
 WHERE partition = $1`, partition); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateOfAChainedColumnIsRefused(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	row := appendMany(t, pool, 3, 1, 1)[0]
	cases := map[string]string{
		"id":              `id = id + 1000`,
		"partition":       `partition = '00000000-0000-0000-0000-000000000004'`,
		"epoch":           `epoch = epoch + 1`,
		"partition_seq":   `partition_seq = partition_seq + 1`,
		"event_id":        `event_id = gen_random_uuid()`,
		"project_id":      `project_id = 4`,
		"signal_type":     `signal_type = 'access.cross_tenant'`,
		"category":        `category = 'content'`,
		"severity":        `severity = 'info'`,
		"occurred_at":     `occurred_at = occurred_at + interval '1 second'`,
		"conversation_id": `conversation_id = gen_random_uuid()`,
		"execution_id":    `execution_id = 'exec-other'`,
		"canonical":       `canonical = canonical || '\x20'::bytea`,
		"prev_hash":       `prev_hash = decode(repeat('11', 32), 'hex')`,
		"hash":            `hash = decode(repeat('11', 32), 'hex')`,
		"recorded_at":     `recorded_at = recorded_at + interval '1 second'`,
	}
	for column, set := range cases {
		t.Run(column, func(t *testing.T) {
			_, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signals SET `+set+` WHERE id = $1`, row.ID)
			if err == nil || !strings.Contains(err.Error(), "append-only") {
				t.Fatalf("an UPDATE of %s was not refused by the trigger: %v", column, err)
			}
		})
	}
	// The clear client key is a side column: the /24 truncation sweeper
	// updates it.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signals SET client_key = '203.0.113.0/24' WHERE id = $1`, row.ID); err != nil {
		t.Fatalf("an UPDATE of the client key was refused: %v", err)
	}
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000003", 1); report.Break != nil {
		t.Fatalf("the chain broke after a client key update: %v", report.Break)
	}
}

func TestDeleteIsRefused(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	appendMany(t, pool, 5, 3, 3)
	rotateEpoch(t, pool, "00000000-0000-0000-0000-000000000005")
	appendMany(t, pool, 5, 3, 3)
	// A test fixture marks epoch 1 as held. Epoch 1 is closed but younger
	// than the security_signal maximum (0304), so it is refused like the
	// current epoch; holds themselves come with E0.7c.
	if _, err := pool.Exec(ctx, `
CREATE TABLE test_held_epochs (partition text, epoch bigint);
INSERT INTO test_held_epochs VALUES ('00000000-0000-0000-0000-000000000005', 1)`); err != nil {
		t.Fatal(err)
	}
	for name, where := range map[string]string{
		"current epoch": `partition = '00000000-0000-0000-0000-000000000005' AND epoch = 2`,
		"held epoch":    `(partition, epoch) IN (SELECT partition, epoch FROM test_held_epochs)`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.security_signals WHERE `+where)
			if err == nil || !strings.Contains(err.Error(), "may not be deleted") {
				t.Fatalf("a DELETE was not refused: %v", err)
			}
		})
	}
	if _, err := pool.Exec(ctx, `TRUNCATE elitea_runtime.security_signals`); err == nil {
		t.Fatal("TRUNCATE was not refused")
	}
	var deletable bool
	if err := pool.QueryRow(ctx, `SELECT elitea_runtime.security_signal_row_deletable('00000000-0000-0000-0000-000000000005', 1)`).Scan(&deletable); err != nil || deletable {
		t.Fatalf("the delete guard answered %v (%v); an unexpired closed epoch is not deletable", deletable, err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signals`).Scan(&rows); err != nil || rows != 6 {
		t.Fatalf("%d rows (%v), want 6", rows, err)
	}
}

func TestVerifierNamesTheBrokenRow(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	const total, target = 10_000, 5_000
	rows := appendMany(t, pool, 9, total, 1000)
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000009", 1); report.Break != nil || report.Checked != total || !report.Current || report.Length != total {
		t.Fatalf("an intact chain: %+v", report)
	}
	victim := rows[target-1]

	expectBreak := func(t *testing.T, reason string) {
		t.Helper()
		report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000009", 1)
		if report.Break == nil {
			t.Fatal("the verifier did not find the change")
		}
		b := report.Break
		if b.Partition != "00000000-0000-0000-0000-000000000009" || b.Epoch != 1 || b.PartitionSeq != target || !strings.Contains(b.Reason, reason) {
			t.Fatalf("break %+v, want partition 9 epoch 1 partition_seq %d (%s)", b, target, reason)
		}
		if report.Checked != target-1 {
			t.Fatalf("checked %d rows before the break, want %d", report.Checked, target-1)
		}
	}

	t.Run("one byte of the chained form", func(t *testing.T) {
		// The byte inside the label "n:4999" becomes "n:4998": valid JSON,
		// another value.
		i := strings.Index(string(victim.Canonical), `"n:4999"`) + 6
		asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET canonical = set_byte(canonical, $2, get_byte(canonical, $2) - 1) WHERE id = $1`, victim.ID, i)
		expectBreak(t, "hash does not match")
		asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET canonical = $2 WHERE id = $1`, victim.ID, victim.Canonical)
	})
	t.Run("a hash", func(t *testing.T) {
		asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET hash = decode(repeat('ab', 32), 'hex') WHERE id = $1`, victim.ID)
		expectBreak(t, "hash does not match")
		asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET hash = $2 WHERE id = $1`, victim.ID, victim.Hash[:])
	})
	t.Run("a queryable column", func(t *testing.T) {
		asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET severity = 'info' WHERE id = $1`, victim.ID)
		expectBreak(t, "severity does not match")
		asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET severity = 'low' WHERE id = $1`, victim.ID)
	})
	t.Run("a removed row", func(t *testing.T) {
		var saved []any
		values := make([]any, 26) // every column of the ledger, trace_id (0323) and the GUID columns (0433) included
		pointers := make([]any, len(values))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := pool.QueryRow(ctx, `SELECT * FROM elitea_runtime.security_signals WHERE id = $1`, victim.ID).Scan(pointers...); err != nil {
			t.Fatal(err)
		}
		saved = values
		asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signals WHERE id = $1`, victim.ID)
		expectBreak(t, "row missing")
		asSuperuser(t, pool, `INSERT INTO elitea_runtime.security_signals VALUES (`+placeholders(len(saved))+`)`, saved...)
	})
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000009", 1); report.Break != nil {
		t.Fatalf("the restored chain does not verify: %v", report.Break)
	}
	t.Run("the newest row removed", func(t *testing.T) {
		last := rows[total-1]
		asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signals WHERE id = $1`, last.ID)
		report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000009", 1)
		if report.Break == nil || report.Break.PartitionSeq != total || !strings.Contains(report.Break.Reason, "row missing") {
			t.Fatalf("removing the newest row: %+v", report.Break)
		}
	})
}

func placeholders(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf("$%d", i+1)
	}
	return strings.Join(parts, ", ")
}

func TestPartitionsAndEpochsVerifyIndependently(t *testing.T) {
	pool := newLedgerPool(t, 4)
	first := appendMany(t, pool, 1, 20, 20)
	rotateEpoch(t, pool, "00000000-0000-0000-0000-000000000001")
	second := appendMany(t, pool, 1, 20, 20)
	appendMany(t, pool, 2, 20, 20)
	appendMany(t, pool, 0, 5, 5)
	if second[0].Epoch != 2 || second[0].PartitionSeq != 1 || first[19].PartitionSeq != 20 {
		t.Fatalf("epoch 2 starts at %d/%d", second[0].Epoch, second[0].PartitionSeq)
	}
	for _, c := range []struct {
		partition string
		epoch     int64
		rows      int64
		current   bool
	}{{"1", 1, 20, false}, {"1", 2, 20, true}, {"2", 1, 20, true}, {"0", 1, 5, true}} {
		report := verifyEpoch(t, pool, c.partition, c.epoch)
		if report.Break != nil || report.Checked != c.rows || report.Current != c.current {
			t.Fatalf("%s/%d: %+v", c.partition, c.epoch, report)
		}
	}
	// Breaking epoch 1 of partition 1 leaves its epoch 2 and partition 2
	// intact.
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET hash = decode(repeat('cd', 32), 'hex') WHERE id = $1`, first[9].ID)
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000001", 1); report.Break == nil || report.Break.PartitionSeq != 10 {
		t.Fatalf("partition 1 epoch 1: %+v", report.Break)
	}
	for _, c := range []struct {
		partition string
		epoch     int64
		rows      int64
	}{{"1", 2, 20}, {"2", 1, 20}, {"0", 1, 5}} {
		if report := verifyEpoch(t, pool, c.partition, c.epoch); report.Break != nil || report.Checked != c.rows {
			t.Fatalf("%s/%d: %+v", c.partition, c.epoch, report)
		}
	}
}

func TestAppendWritesNothingToTheSecurityAuditOutbox(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	counts := func() (outbox, events int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM elitea_runtime.security_audit_outbox),
		                                      (SELECT count(*) FROM elitea_identity.security_audit_events)`).Scan(&outbox, &events); err != nil {
			t.Fatal(err)
		}
		return outbox, events
	}
	outboxBefore, eventsBefore := counts()
	appendMany(t, pool, 4, 100, 10)
	outboxAfter, eventsAfter := counts()
	if outboxAfter != outboxBefore || eventsAfter != eventsBefore {
		t.Fatalf("outbox %d -> %d, security audit events %d -> %d", outboxBefore, outboxAfter, eventsBefore, eventsAfter)
	}
	var stored int64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signals`).Scan(&stored); err != nil || stored != 100 {
		t.Fatalf("%d signals (%v), want 100", stored, err)
	}
}

func TestConcurrentAppendsGiveAGapFreeChain(t *testing.T) {
	pool := newLedgerPool(t, 16)
	ctx := context.Background()
	const writers, each = 8, 50
	appender := NewAppender(nil)
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					_, err := appender.Append(ctx, tx, testEntry(6, w*each+i))
					return err
				}); err != nil {
					t.Errorf("append: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	var rows, distinct, lowest, highest int64
	if err := pool.QueryRow(ctx, `
SELECT count(*), count(DISTINCT partition_seq), min(partition_seq), max(partition_seq)
  FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000006' AND epoch = 1`).Scan(&rows, &distinct, &lowest, &highest); err != nil {
		t.Fatal(err)
	}
	const want = writers * each
	if rows != want || distinct != want || lowest != 1 || highest != want {
		t.Fatalf("chain positions: %d rows, %d distinct, %d..%d; want %d gap-free from 1", rows, distinct, lowest, highest, want)
	}
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000006", 1); report.Break != nil || report.Checked != want {
		t.Fatalf("the concurrent chain: %+v", report)
	}
}

func TestDuplicateEventIDAndRollback(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	appender := NewAppender(nil)
	entry := testEntry(8, 1)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := appender.Append(ctx, tx, entry)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := appender.Append(ctx, tx, entry)
		return err
	})
	if !errors.Is(err, ErrDuplicateEvent) {
		t.Fatalf("a duplicate event id: %v", err)
	}
	// A rolled-back append leaves no row and no head change.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appender.Append(ctx, tx, testEntry(8, 2)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var rows, lastSeq int64
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000008'),
	                                     (SELECT last_seq FROM elitea_runtime.security_signal_heads WHERE partition = '00000000-0000-0000-0000-000000000008')`).Scan(&rows, &lastSeq); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || lastSeq != 1 {
		t.Fatalf("after a rollback: %d rows, head at %d; want 1 and 1", rows, lastSeq)
	}
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000008", 1); report.Break != nil {
		t.Fatal(report.Break)
	}
}

func TestVerifierFindsAMissingOrSkippedHead(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	appendMany(t, pool, 7, 5, 5)
	appendMany(t, pool, 11, 5, 5)

	// Rows in an epoch after the head's.
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET epoch = 2 WHERE partition = '00000000-0000-0000-0000-000000000011' AND partition_seq = 5`)
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000011", 2); report.Break == nil || !strings.Contains(report.Break.Reason, "after the head") {
		t.Fatalf("rows beyond the head's epoch: %+v", report.Break)
	}

	// The head removed behind the trigger.
	asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signal_heads WHERE partition = '00000000-0000-0000-0000-000000000007'`)
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000007", 1); report.Break == nil || !strings.Contains(report.Break.Reason, "head is missing") {
		t.Fatalf("a partition with rows and no head: %+v", report.Break)
	}
	// A partition that never had a row verifies empty.
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000008", 1); report.Break != nil || report.Checked != 0 {
		t.Fatalf("an empty partition: %+v", report)
	}
	// Only the stored partition form is accepted.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, bad := range []string{"007", "+7", "-1", ""} {
		if _, err := VerifyEpoch(ctx, tx, bad, 1, nil); err == nil {
			t.Errorf("partition %q was accepted", bad)
		}
	}
}

func TestHeadOnlyAdvancesOrRotates(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	appendMany(t, pool, 12, 3, 3)
	for name, statement := range map[string]string{
		"move back":        `UPDATE elitea_runtime.security_signal_heads SET last_seq = last_seq - 1 WHERE partition = '00000000-0000-0000-0000-000000000012'`,
		"skip ahead":       `UPDATE elitea_runtime.security_signal_heads SET last_seq = last_seq + 2 WHERE partition = '00000000-0000-0000-0000-000000000012'`,
		"change the hash":  `UPDATE elitea_runtime.security_signal_heads SET last_hash = decode(repeat('11', 32), 'hex') WHERE partition = '00000000-0000-0000-0000-000000000012'`,
		"rotate with rows": `UPDATE elitea_runtime.security_signal_heads SET epoch = epoch + 1 WHERE partition = '00000000-0000-0000-0000-000000000012'`,
		"rename":           `UPDATE elitea_runtime.security_signal_heads SET partition = '00000000-0000-0000-0000-000000000013' WHERE partition = '00000000-0000-0000-0000-000000000012'`,
		"delete":           `DELETE FROM elitea_runtime.security_signal_heads WHERE partition = '00000000-0000-0000-0000-000000000012'`,
		"truncate":         `TRUNCATE elitea_runtime.security_signal_heads`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, statement); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	// Rotation to an empty next epoch is allowed, and appends continue.
	rotateEpoch(t, pool, "00000000-0000-0000-0000-000000000012")
	rows := appendMany(t, pool, 12, 2, 2)
	if rows[1].Epoch != 2 || rows[1].PartitionSeq != 2 {
		t.Fatalf("after rotation: epoch %d seq %d", rows[1].Epoch, rows[1].PartitionSeq)
	}
}

func TestAppendAllLocksPartitionsInOrder(t *testing.T) {
	pool := newLedgerPool(t, 8)
	ctx := context.Background()
	appender := NewAppender(nil)
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 25 {
				// Half the writers list the partitions high to low.
				projects := []int64{3, 5, 0}
				if w%2 == 1 {
					projects = []int64{5, 3, 0}
				}
				entries := make([]Entry, len(projects))
				for k, p := range projects {
					entries[k] = testEntry(p, w*1000+i*10+k)
				}
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					rows, err := appender.AppendAll(ctx, tx, entries)
					if err == nil && rows[0].Partition != PartitionFor(objectids.ProjectIDFromTestNumber(uint64(projects[0]))) {
						err = fmt.Errorf("rows out of input order")
					}
					return err
				}); err != nil {
					t.Errorf("batch: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	for _, partition := range []string{"0", "3", "5"} {
		if report := verifyEpoch(t, pool, partition, 1); report.Break != nil || report.Checked != 100 {
			t.Fatalf("partition %s: %+v", partition, report)
		}
	}
}
