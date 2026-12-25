package securitysignal

// The signal ledger across the switch to GUIDs (ADR-0068, shared 0433): an old
// chain of a partition named by a number is closed by a record, the new chain of
// the project follows the closure, and the verifier accepts old rows and new rows
// of one table. The tests write the old rows and the closing the way the switch
// does (internal/guidswitch closes the heads; its own test runs the whole
// switch), so that the verifier, the triggers and the head start are checked here
// next to the code.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// writeOldChain writes n rows of the old form to the partition named by the
// number: the canonical form holds the number and the row hash is chained over it.
func writeOldChain(t *testing.T, pool *pgxpool.Pool, project int64, n int) {
	t.Helper()
	ctx := context.Background()
	partition := fmt.Sprint(project)
	prev := securityaudit.ZeroHash
	if _, err := pool.Exec(ctx, `INSERT INTO elitea_runtime.security_signal_heads (partition) VALUES ($1)`, partition); err != nil {
		t.Fatal(err)
	}
	typ, disposition := "access.authz_denied", DispositionRejected
	if project == 0 {
		typ, disposition = "platform.sink_changed", DispositionObserved
	}
	category, _, _ := strings.Cut(typ, ".")
	for i := 1; i <= n; i++ {
		at := time.Date(2026, 12, 2, 9, 0, i, 0, time.UTC)
		c := LegacyCanonical{
			Form: LegacyCanonicalForm, Partition: partition, Epoch: 1, PartitionSeq: int64(i),
			EventID: uuid.NewString(), Time: at.Format(timeLayout), ProjectID: project,
			Signal: Signal{Type: typ, TaxonomyVersion: TaxonomyVersion, Category: category, Severity: SeverityLow,
				DefaultSeverity: SeverityLow, Disposition: disposition, Attribution: "resolved", Origin: "server"},
		}
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		hash := securityaudit.ChainHash(prev, raw)
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.security_signals (partition, epoch, partition_seq, event_id, project_id, signal_type, category, severity, occurred_at, canonical, prev_hash, hash)
VALUES ($1, 1, $2, $3::uuid, $4, $5, $6, 'low', $7, $8, $9, $10)`,
				partition, i, c.EventID, project, typ, category, at, raw, prev[:], hash[:]); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE elitea_runtime.security_signal_heads SET last_seq = $2, last_hash = $3 WHERE partition = $1`, partition, i, hash[:])
			return err
		}); err != nil {
			t.Fatalf("old row %d: %v", i, err)
		}
		prev = hash
	}
}

// closeOldChain closes the old partition to the GUID, as the switch does: one
// closure record that names the last epoch, row and hash, and the mark on the head.
func closeOldChain(t *testing.T, pool *pgxpool.Pool, partition, guid string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_chain_closures (partition, project_guid, mapping_sha256, last_epoch, last_seq, last_hash)
SELECT h.partition, $2::uuid, 'none', h.epoch, h.last_seq, h.last_hash
  FROM elitea_runtime.security_signal_heads h WHERE h.partition = $1`, partition, guid); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE elitea_runtime.security_signal_heads SET closed_to = $2 WHERE partition = $1`, partition, guid)
		return err
	}); err != nil {
		t.Fatalf("close %s: %v", partition, err)
	}
}

func verifyWhole(t *testing.T, pool *pgxpool.Pool, partition string) PartitionReport {
	t.Helper()
	ctx := context.Background()
	var report PartitionReport
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		report, err = VerifyPartition(ctx, tx, partition, nil)
		return err
	}); err != nil {
		t.Fatalf("VerifyPartition %s: %v", partition, err)
	}
	return report
}

func checked(r PartitionReport) (n int64) {
	for _, e := range r.Epochs {
		n += e.Checked
	}
	return n
}

func appendForGUID(t *testing.T, pool *pgxpool.Pool, project objectids.ProjectID, n int, actor string) []Row {
	t.Helper()
	ctx := context.Background()
	appender := NewAppender(nil)
	var out []Row
	for i := 0; i < n; i++ {
		e := Entry{
			EventID: uuid.NewString(), Time: time.Date(2027, 1, 5, 9, 0, i, 0, time.UTC), ProjectID: project,
			Actor: Actor{Type: "user", ID: actor, Role: "subject"},
			Signal: Signal{Type: "access.authz_denied", TaxonomyVersion: TaxonomyVersion, Category: "access",
				Severity: SeverityLow, DefaultSeverity: SeverityLow, Disposition: DispositionRejected, Attribution: "resolved", Origin: "server"},
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			row, err := appender.Append(ctx, tx, e)
			out = append(out, row)
			return err
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	return out
}

// oldAndNew seeds an old chain of three rows for the project number 5, closes it to
// the GUID of the project, and appends two rows of the new form to the GUID.
func oldAndNew(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	pool, guid, _ := oldAndNewFor(t, testSurrogate)
	return pool, guid
}

func oldAndNewFor(t *testing.T, actor string) (*pgxpool.Pool, string, objectids.ProjectID) {
	t.Helper()
	pool := newLedgerPool(t, 4)
	project := objectids.ProjectIDFromTestNumber(5)
	guid := project.String()
	writeOldChain(t, pool, 5, 3)
	closeOldChain(t, pool, "5", guid)
	appendForGUID(t, pool, project, 2, actor)
	return pool, guid, project
}

func TestOldClosedChainAndNewChainVerifyInOneTable(t *testing.T) {
	pool, guid := oldAndNew(t)
	old := verifyWhole(t, pool, "5")
	if old.Break != nil || checked(old) != 3 {
		t.Fatalf("old chain: %+v checked %d", old.Break, checked(old))
	}
	fresh := verifyWhole(t, pool, guid)
	if fresh.Break != nil || checked(fresh) != 2 {
		t.Fatalf("new chain: %+v checked %d", fresh.Break, checked(fresh))
	}
	if fresh.Epochs[0].Start != StartJoined {
		t.Fatalf("the new chain starts %q, want %q", fresh.Epochs[0].Start, StartJoined)
	}
	var sameHash bool
	if err := pool.QueryRow(context.Background(), `
SELECT s.prev_hash = c.last_hash
  FROM elitea_runtime.security_signals s, elitea_runtime.security_signal_chain_closures c
 WHERE s.partition = $1 AND s.partition_seq = 1 AND c.partition = '5'`, guid).Scan(&sameHash); err != nil || !sameHash {
		t.Fatalf("the first new row does not chain over the closure: %v %v", sameHash, err)
	}
	var rows int
	_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signals WHERE project_id IS NOT NULL`).Scan(&rows)
	if rows != 3 {
		t.Fatalf("%d rows hold a project number, want the 3 old ones", rows)
	}
}

// dropPartitionCheck takes off the check that ties the GUID columns of a row to its
// partition, as an attacker holding the database superuser could, so that the
// tests reach the verifier with a row that the database alone would have refused.
func dropPartitionCheck(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `ALTER TABLE elitea_runtime.security_signals DROP CONSTRAINT security_signals_partition_is_project`); err != nil {
		t.Fatal(err)
	}
}

func TestTamperingWithANewRowIsFound(t *testing.T) {
	other := objectids.ProjectIDFromTestNumber(6).String()
	for name, tamper := range map[string]string{
		"the project guid column":     `UPDATE elitea_runtime.security_signals SET project_guid = '` + other + `' WHERE partition = $1 AND partition_seq = 2`,
		"the agent guid column":       `UPDATE elitea_runtime.security_signals SET agent_guid = '` + other + `' WHERE partition = $1 AND partition_seq = 2`,
		"the guid of the canonical":   `UPDATE elitea_runtime.security_signals SET canonical = convert_to(replace(convert_from(canonical, 'UTF8'), partition, '` + other + `'), 'UTF8') WHERE partition = $1 AND partition_seq = 2`,
		"a number added to a new row": `UPDATE elitea_runtime.security_signals SET project_id = 5 WHERE partition = $1 AND partition_seq = 2`,
	} {
		t.Run(name, func(t *testing.T) {
			pool, guid := oldAndNew(t)
			dropPartitionCheck(t, pool)
			asSuperuser(t, pool, tamper, guid)
			report := verifyWhole(t, pool, guid)
			if report.Break == nil || report.Break.PartitionSeq != 2 {
				t.Fatalf("not found at row 2: %+v", report.Break)
			}
		})
	}
}

func TestTamperingWithAnOldRowIsFound(t *testing.T) {
	for name, tamper := range map[string]string{
		"the project number":         `UPDATE elitea_runtime.security_signals SET project_id = 6 WHERE partition = '5' AND partition_seq = 2`,
		"a guid added to an old row": `UPDATE elitea_runtime.security_signals SET project_guid = '` + objectids.ProjectIDFromTestNumber(5).String() + `' WHERE partition = '5' AND partition_seq = 2`,
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := oldAndNew(t)
			dropPartitionCheck(t, pool)
			asSuperuser(t, pool, tamper)
			if report := verifyWhole(t, pool, "5"); report.Break == nil || report.Break.PartitionSeq != 2 {
				t.Fatalf("not found at row 2: %+v", report.Break)
			}
		})
	}
}

func TestTheClosureLinksTheTwoChains(t *testing.T) {
	for name, tamper := range map[string]string{
		"the closure hash changed": `UPDATE elitea_runtime.security_signal_chain_closures SET last_hash = decode(repeat('11', 32), 'hex') WHERE partition = '5'`,
		"the closure removed":      `DELETE FROM elitea_runtime.security_signal_chain_closures WHERE partition = '5'`,
		"the closure moved":        `UPDATE elitea_runtime.security_signal_chain_closures SET last_seq = 2 WHERE partition = '5'`,
	} {
		t.Run(name, func(t *testing.T) {
			pool, guid := oldAndNew(t)
			asSuperuser(t, pool, tamper)
			if report := verifyWhole(t, pool, guid); report.Break == nil || !strings.Contains(report.Break.Reason, "closure") {
				t.Fatalf("the new chain verifies over a broken closure: %+v", report.Break)
			}
			if report := verifyWhole(t, pool, "5"); report.Break == nil || !strings.Contains(report.Break.Reason, "closure") {
				t.Fatalf("the closed chain verifies over a broken closure: %+v", report.Break)
			}
		})
	}
}

func TestTheLedgerStaysAppendOnlyAcrossTheSwitch(t *testing.T) {
	pool, guid := oldAndNew(t)
	ctx := context.Background()
	for name, statement := range map[string]string{
		"change a guid column of a new row": `UPDATE elitea_runtime.security_signals SET project_guid = '` + objectids.ProjectIDFromTestNumber(6).String() + `' WHERE partition = '` + guid + `' AND partition_seq = 1`,
		"change an old row":                 `UPDATE elitea_runtime.security_signals SET severity = 'high' WHERE partition = '5' AND partition_seq = 1`,
		"delete a new row":                  `DELETE FROM elitea_runtime.security_signals WHERE partition = '` + guid + `' AND partition_seq = 2`,
		"delete an old row":                 `DELETE FROM elitea_runtime.security_signals WHERE partition = '5' AND partition_seq = 3`,
		"change a closure":                  `UPDATE elitea_runtime.security_signal_chain_closures SET last_seq = 1 WHERE partition = '5'`,
		"delete a closure":                  `DELETE FROM elitea_runtime.security_signal_chain_closures WHERE partition = '5'`,
		"reopen a closed head":              `UPDATE elitea_runtime.security_signal_heads SET closed_to = NULL WHERE partition = '5'`,
		"move a closed head":                `UPDATE elitea_runtime.security_signal_heads SET last_seq = 4 WHERE partition = '5'`,
		"write to a closed partition": `INSERT INTO elitea_runtime.security_signals (partition, epoch, partition_seq, event_id, signal_type, category, severity, occurred_at, canonical, prev_hash, hash)
SELECT partition, 1, 4, gen_random_uuid(), signal_type, category, severity, occurred_at, canonical, hash, hash FROM elitea_runtime.security_signals WHERE partition = '5' AND partition_seq = 3`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, statement); err == nil {
				t.Fatal("the statement was accepted")
			}
		})
	}
	if report := verifyWhole(t, pool, guid); report.Break != nil {
		t.Fatalf("the refused statements changed the chain: %+v", report.Break)
	}
}

func TestErasingASubjectKeepsOldAndNewChainsValid(t *testing.T) {
	ctx := context.Background()
	pool := newLedgerPool(t, 4)
	var user = objectids.UserIDFromTestNumber(987654321)
	var surrogate string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		surrogate, err = SurrogateFor(ctx, tx, user)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	project := objectids.ProjectIDFromTestNumber(5)
	writeOldChain(t, pool, 5, 3)
	closeOldChain(t, pool, "5", project.String())
	appendForGUID(t, pool, project, 2, surrogate)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		out, err := NewEraser(ErasureConfig{}).EraseUsers(ctx, tx, []objectids.UserID{user})
		if err == nil && out.Erased != 1 {
			err = fmt.Errorf("erased %d, want 1", out.Erased)
		}
		return err
	}); err != nil {
		t.Fatalf("erase: %v", err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`, user).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the mapping of the erased person is still there: %d %v", left, err)
	}
	for _, partition := range []string{"5", project.String()} {
		if report := verifyWhole(t, pool, partition); report.Break != nil {
			t.Fatalf("partition %s after the erasure: %+v", partition, report.Break)
		}
	}
}

// A hold made after the switch names the project by GUID only. It pins the old
// closed epochs of the project as well as the new ones; an agent hold, which
// cannot be matched to an old row by number, pins the whole old partition.
func TestAHoldMadeAfterTheSwitchPinsTheOldClosedChain(t *testing.T) {
	pool, guid := oldAndNew(t)
	ctx := context.Background()
	if pinnedAt(t, pool, "5", 1) || pinnedAt(t, pool, guid, 1) {
		t.Fatal("pinned without a hold")
	}
	var holdID objectids.ObjectID
	if err := pool.QueryRow(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, project_guid, reason, created_by)
VALUES ('project', $1::uuid, 'matter 17', '00000000-0000-0000-0000-000000000001') RETURNING id`, guid).Scan(&holdID); err != nil {
		t.Fatal(err)
	}
	if !pinnedAt(t, pool, "5", 1) || !pinnedAt(t, pool, guid, 1) {
		t.Fatal("a project hold by GUID did not pin the old and the new epoch")
	}
	var deletable bool
	if err := pool.QueryRow(ctx, `SELECT elitea_runtime.security_signal_row_deletable('5', 1)`).Scan(&deletable); err != nil || deletable {
		t.Fatalf("the old epoch of a held project is deletable: %v %v", deletable, err)
	}
	releaseHold(t, pool, holdID)
	if pinnedAt(t, pool, "5", 1) {
		t.Fatal("a released hold still pins")
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, project_guid, agent_guid, reason, created_by)
VALUES ('agent', $1::uuid, gen_random_uuid(), 'matter 18', '00000000-0000-0000-0000-000000000001')`, guid); err != nil {
		t.Fatal(err)
	}
	if !pinnedAt(t, pool, "5", 1) {
		t.Fatal("an agent hold by GUID did not pin the old partition of its project")
	}
	// Another project's old partition stays free.
	writeOldChain(t, pool, 6, 1)
	closeOldChain(t, pool, "6", objectids.ProjectIDFromTestNumber(6).String())
	if pinnedAt(t, pool, "6", 1) {
		t.Fatal("a hold of another project pinned this partition")
	}
}

// A new head is refused while an old head is open, and while the old head closed
// to it has no closure record: the chain would start at the zero hash.
func TestANewHeadIsRefusedUntilTheOldChainIsClosed(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	project := objectids.ProjectIDFromTestNumber(5)
	guid := project.String()
	writeOldChain(t, pool, 5, 2)
	create := func() error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return createHead(ctx, tx, guid) })
	}
	if err := create(); err == nil {
		t.Fatal("a head was created while the old head is open")
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_heads SET closed_to = $1 WHERE partition = '5'`, guid); err != nil {
		t.Fatal(err)
	}
	if err := create(); err == nil {
		t.Fatal("a head was created for an old head with no closure record")
	}
}

// An old platform window has project_id NULL after the switch and is still swept.
func TestAnOldPlatformWindowWithNullProjectIsClaimed(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `ALTER TABLE elitea_runtime.security_signal_windows ALTER COLUMN project_id DROP NOT NULL`); err != nil {
		t.Skipf("the window column cannot hold NULL here: %v", err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE elitea_runtime.security_signal_windows ALTER COLUMN project_id TYPE uuid USING NULL`); err != nil {
		t.Skipf("the window column is not converted here: %v", err)
	}
	var id objectids.ObjectID
	if err := pool.QueryRow(ctx, `
INSERT INTO elitea_runtime.security_signal_windows (window_key, window_start, window_end, partition, project_id, signal_type, first_event_id, first_seen, last_seen)
VALUES ('k', now() - interval '2 hours', now() - interval '1 hour', '0', NULL, 'platform.sink_changed', gen_random_uuid(), now(), now()) RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var project objectids.ProjectID
	if err := pool.QueryRow(ctx, claimSQL, id, time.Now()).Scan(new(objectids.ObjectID), new(string), new(time.Time), new(string), &project,
		new(string), new(string), new(time.Time), new(time.Time), new(int64), new([]string), new([]byte), new(*string)); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if project != (objectids.ProjectID{}) {
		t.Fatalf("project %s, want the nil GUID", project)
	}
}
