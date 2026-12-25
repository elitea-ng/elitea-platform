package securitysignalretention

// The epoch sweeper against a real PostgreSQL holding the REAL elitea-main
// tables: the retention policy (0195, 0300), the ledger (0294) and the
// expired-epoch delete case plus the 400-day seed (0304) are applied as
// they are, so a change to a column or to the delete function fails here.
// Ledger rows are inserted with chosen recorded_at values (an INSERT is not
// guarded), chained with the ledger's hash rule, so ages need no clock and
// no sleep. Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/retentionpolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/testpg"
)

const migrationsDir = "../../../elitea-main/migrations/shared"

// The migrations, in order: the holds (0195), the ledger (0294), its
// subjects (0295), the retention class (0300), the expired-epoch case
// (0304) and the legal hold pin test (0308).
var migrationFiles = []string{
	"0195_retention_policy.sql",
	"0294_security_signal_ledger.sql",
	"0295_security_signal_subjects.sql",
	"0300_retention_class_security_signal.sql",
	"0304_security_signal_epoch_retention.sql",
	"0308_security_signal_legal_hold.sql",
}

var databaseSequence atomic.Uint64

// newLedgerDB creates an isolated database with the real tables and returns
// its pool configuration and a pool.
func newLedgerDB(t *testing.T) (*pgxpool.Config, *pgxpool.Pool) {
	t.Helper()
	cfg, pool := newLedgerDBWith(t, migrationFiles)
	convertCatalog(t, pool)
	return cfg, pool
}

// guidFiles are the migrations that give the evidence tables their GUID
// columns: the audit rows and the holds (0432), the ledgers (0433) and the
// people (0436).
var guidFiles = []string{
	"0432_audit_guid_chains.sql",
	"0433_ledger_guid_chains.sql",
	"0436_user_guid_evidence.sql",
}

// convertCatalog brings the empty tables to the converted catalog, the only one
// the scheduler runs on.
func convertCatalog(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `CREATE SCHEMA IF NOT EXISTS centry`); err != nil {
		t.Fatal(err)
	}
	for _, name := range guidFiles {
		applyFile(t, pool, name)
	}
	if err := testpg.RetypeIDColumns(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
}

// newLedgerDBWith is newLedgerDB with the given migrations only.
func newLedgerDBWith(t *testing.T, files []string) (*pgxpool.Config, *pgxpool.Pool) {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the security signal retention integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	databaseName := fmt.Sprintf("elitea_signal_ret_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), databaseSequence.Add(1))
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{databaseName}.Sanitize()); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse ELITEA_TEST_DATABASE_URL: %v", err)
	}
	cfg.ConnConfig.Database = databaseName
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dropCancel()
		dropPool, dropErr := pgxpool.New(dropCtx, databaseURL)
		if dropErr != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{databaseName}.Sanitize()+" WITH (FORCE)")
	})
	pool := openPool(t, cfg)
	for _, name := range files {
		applyFile(t, pool, name)
	}
	return cfg, pool
}

// openPool opens a pool on the isolated database (ConnString would name the
// original one, so the configuration is copied instead).
func openPool(t *testing.T, base *pgxpool.Config) *pgxpool.Pool {
	t.Helper()
	cfg := base.Copy()
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func applyFile(t *testing.T, pool *pgxpool.Pool, name string) {
	t.Helper()
	sql, err := os.ReadFile(filepath.Join(migrationsDir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), string(sql))
		return err
	}); err != nil {
		t.Fatalf("apply %s: %v", name, err)
	}
}

// insertEpoch writes n chained rows of one (partition, epoch), the newest
// recorded at newest and each earlier row a second before the next. It
// returns the last hash.
func insertEpoch(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64, n int, newest time.Time) []byte {
	t.Helper()
	return insertEpochKeyed(t, pool, partition, epoch, n, newest, nil)
}

// holdKey sets one legal hold column (shared 0308) of one row, or its
// signal_type (an epoch link is "chain.epoch_link").
type holdKey struct {
	seq    int
	column string
	value  any
}

// insertEpochKeyed is insertEpoch with legal hold columns set on chosen
// rows (an INSERT may write them; the append-only trigger refuses any later
// change).
func insertEpochKeyed(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64, n int, newest time.Time, keys []holdKey) []byte {
	t.Helper()
	ctx := context.Background()
	prev := make([]byte, 32)
	batch := &pgx.Batch{}
	for i := 1; i <= n; i++ {
		canonical := []byte(fmt.Sprintf(`{"partition":%q,"epoch":%d,"partition_seq":%d}`, partition, epoch, i))
		sum := sha256.Sum256(append(append([]byte{}, prev...), canonical...))
		recorded := newest.Add(-time.Duration(n-i) * time.Second)
		cols, vals := "", ""
		signalType := "access.authz_denied"
		number, guid, _ := partitionProject(t, partition)
		args := []any{partition, epoch, i, uuid.NewString(), number, recorded, canonical, prev, sum[:]}
		if guid != nil {
			// A row after the switch: the project is named by project_guid (shared 0433).
			args = append(args, guid)
			cols += ", project_guid"
			vals += fmt.Sprintf(", $%d", len(args))
		}
		for _, k := range keys {
			switch {
			case k.seq != i:
			case k.column == "signal_type":
				signalType = k.value.(string)
			default:
				args = append(args, k.value)
				cols += ", " + k.column
				vals += fmt.Sprintf(", $%d", len(args))
			}
		}
		args = append(args, signalType)
		batch.Queue(fmt.Sprintf(`
INSERT INTO elitea_runtime.security_signals
    (partition, epoch, partition_seq, event_id, project_id, signal_type, category, severity,
     occurred_at, canonical, prev_hash, hash, recorded_at`+cols+`)
VALUES ($1, $2, $3, $4::uuid, $5, $%[1]d, split_part($%[1]d, '.', 1), 'low', $6, $7, $8, $9, $6`+vals+`)`, len(args)), args...)
		prev = sum[:]
	}
	if err := pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("insert partition %s epoch %d: %v", partition, epoch, err)
	}
	return prev
}

// gp is the partition of test project n after the switch: the project's GUID.
func gp(n int) string { return objectids.ProjectIDFromTestNumber(uint64(n)).String() }

// nilPartition is the platform partition after the switch.
const nilPartition = "00000000-0000-0000-0000-000000000000"

// partitionProject says what the partition names: a project GUID (guid is set,
// and project is nil for the platform) or the number of before the switch.
func partitionProject(t *testing.T, partition string) (number any, guid any, project any) {
	t.Helper()
	if id, err := uuid.Parse(partition); err == nil {
		if id == uuid.Nil {
			return nil, partition, nil
		}
		return nil, partition, partition
	}
	n := mustInt(t, partition)
	return n, nil, n
}

func mustInt(t *testing.T, s string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// setHead creates a partition head at (epoch, lastSeq, lastHash).
func setHead(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64, lastSeq int, lastHash []byte) {
	t.Helper()
	if lastHash == nil {
		lastHash = make([]byte, 32)
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.security_signal_heads (partition, epoch, last_seq, last_hash) VALUES ($1, $2, $3, $4)`,
		partition, epoch, lastSeq, lastHash); err != nil {
		t.Fatalf("head %s: %v", partition, err)
	}
}

// epochRows returns the stored partition_seq values of one epoch, ascending.
func epochRows(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64) []int64 {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT partition_seq FROM elitea_runtime.security_signals WHERE partition = $1 AND epoch = $2 ORDER BY partition_seq`,
		partition, epoch)
	if err != nil {
		t.Fatal(err)
	}
	seqs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return seqs
}

// prefixVerifies recomputes one epoch's chain from partition_seq 1 the way
// elitea-main's VerifyEpoch does for a closed epoch: contiguous positions
// from 1, each prev_hash the previous hash, each hash sha256(prev||canonical).
func prefixVerifies(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64) (int, bool) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT partition_seq, canonical, prev_hash, hash FROM elitea_runtime.security_signals
 WHERE partition = $1 AND epoch = $2 ORDER BY partition_seq`, partition, epoch)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	prev := make([]byte, 32)
	n := 0
	for rows.Next() {
		var seq int64
		var canonical, prevHash, hash []byte
		if err := rows.Scan(&seq, &canonical, &prevHash, &hash); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(append(append([]byte{}, prev...), canonical...))
		if seq != int64(n+1) || !bytes.Equal(prevHash, prev) || !bytes.Equal(hash, sum[:]) {
			return n, false
		}
		prev = hash
		n++
	}
	return n, rows.Err() == nil
}

func newSweeper(t *testing.T, pool *pgxpool.Pool, policy retentionpolicy.Reader, cfg Config) *Sweeper {
	t.Helper()
	if policy == nil {
		policy = retentionpolicy.NewPlatformReader(pool, retentionpolicy.ClassSecuritySignal)
	}
	s, err := New(pool, openGate, policy, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func ago(d int) time.Time { return time.Now().Add(-time.Duration(d) * 24 * time.Hour) }

// The seeded, never-saved row is 400 days after 0304, and a sweep with it
// removes every row of an expired epoch and no row of a current one, across
// three epochs of one partition. An open epoch is never deleted, however
// old; a closed epoch younger than the maximum stays.
func TestSweepRemovesExpiredEpochsAndNoCurrentOne(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()

	var maxDays *int
	var updatedBy *string
	if err := pool.QueryRow(ctx, `
SELECT max_age_days, updated_by FROM elitea_runtime.retention_policy
 WHERE data_class = 'security_signal' AND scope = 'platform'`).Scan(&maxDays, &updatedBy); err != nil {
		t.Fatal(err)
	}
	if maxDays == nil || *maxDays != 400 || updatedBy != nil {
		t.Fatalf("seeded security_signal row: max %v updated_by %v, want 400 and never saved", maxDays, updatedBy)
	}

	// Partition 7: epochs 1 and 2 expired and closed, epoch 3 current.
	insertEpoch(t, pool, "7", 1, 12, ago(500))
	insertEpoch(t, pool, "7", 2, 9, ago(401))
	head := insertEpoch(t, pool, "7", 3, 5, ago(10))
	setHead(t, pool, "7", 3, 5, head)
	// Partition 8: its only closed epoch expired; its OPEN epoch is older
	// than the maximum too and must stay.
	insertEpoch(t, pool, "8", 1, 4, ago(700))
	head = insertEpoch(t, pool, "8", 2, 3, ago(450))
	setHead(t, pool, "8", 2, 3, head)
	// Partition 9: a closed epoch younger than the maximum.
	insertEpoch(t, pool, "9", 1, 4, ago(399))
	setHead(t, pool, "9", 2, 0, nil)
	// The platform partition: one expired closed epoch.
	insertEpoch(t, pool, "0", 1, 6, ago(420))
	head = insertEpoch(t, pool, "0", 2, 2, ago(1))
	setHead(t, pool, "0", 2, 2, head)

	stats, err := newSweeper(t, pool, nil, Config{BatchSize: 5}).Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if stats.MaxAgeDays != 400 || stats.Deleted != 12+9+4+6 || stats.Epochs != 4 || !stats.Drained {
		t.Fatalf("stats %+v", stats)
	}
	for _, c := range []struct {
		partition string
		epoch     int64
		rows      int
	}{{"7", 1, 0}, {"7", 2, 0}, {"7", 3, 5}, {"8", 1, 0}, {"8", 2, 3}, {"9", 1, 4}, {"0", 1, 0}, {"0", 2, 2}} {
		if got := len(epochRows(t, pool, c.partition, c.epoch)); got != c.rows {
			t.Errorf("partition %s epoch %d: %d rows, want %d", c.partition, c.epoch, got, c.rows)
		}
	}
	// The kept epochs still verify; a second sweep is a no-op.
	for _, c := range []struct {
		partition string
		epoch     int64
	}{{"7", 3}, {"8", 2}, {"9", 1}, {"0", 2}} {
		if _, ok := prefixVerifies(t, pool, c.partition, c.epoch); !ok {
			t.Errorf("partition %s epoch %d no longer verifies", c.partition, c.epoch)
		}
	}
	again, err := newSweeper(t, pool, nil, Config{}).Sweep(ctx)
	if err != nil || again.Deleted != 0 || !again.Drained {
		t.Fatalf("second sweep: %+v %v", again, err)
	}
}

// The trigger refuses a direct DELETE of a row of an unexpired epoch (closed
// or current) and of an open epoch however old, while the sweeper's path
// succeeds for an expired one.
func TestTriggerRefusesWhatTheSweeperMayNotDelete(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	insertEpoch(t, pool, "5", 1, 3, ago(500))
	insertEpoch(t, pool, "5", 2, 3, ago(30))
	head := insertEpoch(t, pool, "5", 3, 3, ago(1))
	setHead(t, pool, "5", 3, 3, head)
	head = insertEpoch(t, pool, "6", 1, 3, ago(900))
	setHead(t, pool, "6", 1, 3, head)

	for name, where := range map[string]string{
		"closed, unexpired epoch":   `partition = '5' AND epoch = 2`,
		"current epoch":             `partition = '5' AND epoch = 3`,
		"open epoch past the limit": `partition = '6' AND epoch = 1`,
		"a whole partition":         `partition = '5'`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.security_signals WHERE `+where)
			if err == nil || !strings.Contains(err.Error(), "may not be deleted") {
				t.Fatalf("a DELETE was not refused: %v", err)
			}
		})
	}
	stats, err := newSweeper(t, pool, nil, Config{}).Sweep(ctx)
	if err != nil || stats.Deleted != 3 {
		t.Fatalf("sweep: %+v %v", stats, err)
	}
	if got := len(epochRows(t, pool, "5", 1)); got != 0 {
		t.Fatalf("expired epoch kept %d rows", got)
	}
	if got := len(epochRows(t, pool, "5", 2)) + len(epochRows(t, pool, "5", 3)) + len(epochRows(t, pool, "6", 1)); got != 9 {
		t.Fatalf("%d unexpired or open rows left, want 9", got)
	}
}

// A saved keep-forever row deletes nothing, and 0304 run again never moves
// a saved row.
func TestSavedKeepForeverDeletesNothing(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	insertEpoch(t, pool, "3", 1, 4, ago(3000))
	setHead(t, pool, "3", 2, 0, nil)
	if _, err := pool.Exec(ctx, `
UPDATE elitea_runtime.retention_policy SET max_age_days = NULL, updated_by = '00000000-0000-0000-0000-000000000001'
 WHERE data_class = 'security_signal' AND scope = 'platform'`); err != nil {
		t.Fatal(err)
	}
	applyFile(t, pool, "0304_security_signal_epoch_retention.sql")
	stats, err := newSweeper(t, pool, nil, Config{}).Sweep(ctx)
	if err != nil || !stats.KeptForever || stats.Deleted != 0 {
		t.Fatalf("stats %+v err %v", stats, err)
	}
	var deletable bool
	if err := pool.QueryRow(ctx, `SELECT elitea_runtime.security_signal_row_deletable('3', 1)`).Scan(&deletable); err != nil || deletable {
		t.Fatalf("keep forever: deletable %v (%v)", deletable, err)
	}
	if got := len(epochRows(t, pool, "3", 1)); got != 4 {
		t.Fatalf("%d rows left, want 4", got)
	}
}

// A pass that ends inside an epoch (batch budget spent) leaves a prefix
// that still verifies from partition_seq 1, because the newest rows go
// first; the next pass finishes the epoch.
func TestInterruptedEpochLeavesAVerifiablePrefix(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	insertEpoch(t, pool, "4", 1, 10, ago(500))
	head := insertEpoch(t, pool, "4", 2, 2, ago(1))
	setHead(t, pool, "4", 2, 2, head)

	sweeper := newSweeper(t, pool, nil, Config{BatchSize: 4, MaxBatchesPerPass: 1})
	stats, err := sweeper.Sweep(ctx)
	if err != nil || stats.Deleted != 4 || stats.Drained || stats.Epochs != 0 {
		t.Fatalf("first pass: %+v %v", stats, err)
	}
	if seqs := epochRows(t, pool, "4", 1); len(seqs) != 6 || seqs[0] != 1 || seqs[5] != 6 {
		t.Fatalf("after one batch the epoch holds %v, want the prefix 1..6", seqs)
	}
	if n, ok := prefixVerifies(t, pool, "4", 1); !ok || n != 6 {
		t.Fatalf("the remaining prefix does not verify (%d rows)", n)
	}
	for pass := 0; pass < 3; pass++ {
		if _, err := sweeper.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(epochRows(t, pool, "4", 1)); got != 0 {
		t.Fatalf("%d rows left after the following passes", got)
	}
	if n, ok := prefixVerifies(t, pool, "4", 2); !ok || n != 2 {
		t.Fatalf("the current epoch no longer verifies")
	}
}

// The delete function is the authority: when the policy is lengthened
// between two batches, a sweeper still holding the old maximum deletes
// nothing more (no error), and what is left is a verifiable prefix.
func TestPolicyLengthenedBetweenBatchesStopsTheDeletion(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	insertEpoch(t, pool, "2", 1, 10, ago(500))
	setHead(t, pool, "2", 2, 0, nil)

	if stats, err := newSweeper(t, pool, nil, Config{BatchSize: 4, MaxBatchesPerPass: 1}).Sweep(ctx); err != nil || stats.Deleted != 4 {
		t.Fatalf("first batch: %+v %v", stats, err)
	}
	if _, err := pool.Exec(ctx, `
UPDATE elitea_runtime.retention_policy SET max_age_days = 1000, updated_by = '00000000-0000-0000-0000-000000000001'
 WHERE data_class = 'security_signal' AND scope = 'platform'`); err != nil {
		t.Fatal(err)
	}
	stale := fixedPolicy(retentionpolicy.Decision{Set: true, MaxAgeDays: days(400)})
	stats, err := newSweeper(t, pool, stale, Config{BatchSize: 4}).Sweep(ctx)
	if err != nil || stats.Deleted != 0 || stats.Refused != 1 || stats.Drained {
		t.Fatalf("after the policy change: %+v %v", stats, err)
	}
	if n, ok := prefixVerifies(t, pool, "2", 1); !ok || n != 6 {
		t.Fatalf("the kept prefix does not verify (%d rows)", n)
	}
}

// An epoch the hold seam (E4.9) keeps is not deleted, and the pass does not
// claim it drained.
func TestHeldEpochIsKept(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	insertEpoch(t, pool, "11", 1, 3, ago(500))
	setHead(t, pool, "11", 2, 0, nil)
	insertEpoch(t, pool, "12", 1, 3, ago(500))
	setHead(t, pool, "12", 2, 0, nil)
	hold := func(_ context.Context, e Epoch) (bool, error) { return e.Partition == "11", nil }
	stats, err := newSweeper(t, pool, nil, Config{Hold: hold}).Sweep(ctx)
	if err != nil || stats.Held != 1 || stats.Deleted != 3 || stats.Drained {
		t.Fatalf("stats %+v err %v", stats, err)
	}
	if got := len(epochRows(t, pool, "11", 1)); got != 3 {
		t.Fatalf("held epoch: %d rows, want 3", got)
	}
}

// Two replicas sweeping at once delete every expired row exactly once: the
// rows each reports add up to the rows that existed, and every partition
// keeps its current epoch.
func TestTwoReplicasDeleteOnce(t *testing.T) {
	cfg, pool := newLedgerDB(t)
	ctx := context.Background()
	const partitions, perEpoch = 16, 23
	for p := 1; p <= partitions; p++ {
		partition := strconv.Itoa(100 + p)
		insertEpoch(t, pool, partition, 1, perEpoch, ago(600))
		insertEpoch(t, pool, partition, 2, perEpoch, ago(500))
		head := insertEpoch(t, pool, partition, 3, 2, ago(1))
		setHead(t, pool, partition, 3, 2, head)
	}
	replicas := []*Sweeper{
		newSweeper(t, openPool(t, cfg), nil, Config{BatchSize: 5}),
		newSweeper(t, openPool(t, cfg), nil, Config{BatchSize: 5}),
	}
	var deleted atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, len(replicas))
	for _, r := range replicas {
		wg.Add(1)
		go func(r *Sweeper) {
			defer wg.Done()
			for range 20 {
				stats, err := r.Sweep(ctx)
				if err != nil {
					errs <- err
					return
				}
				deleted.Add(stats.Deleted)
				if stats.Drained {
					return
				}
			}
		}(r)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("replica: %v", err)
	}
	// A replica that saw only busy partitions may stop before the other
	// finished; passes of one replica drain what is left (bounded).
	for range 50 {
		final, err := replicas[0].Sweep(ctx)
		if err != nil {
			t.Fatal(err)
		}
		deleted.Add(final.Deleted)
		if final.Drained {
			break
		}
	}
	if want := int64(partitions * perEpoch * 2); deleted.Load() != want {
		t.Fatalf("replicas reported %d deleted rows, want %d", deleted.Load(), want)
	}
	var left, current int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE epoch < 3), count(*) FILTER (WHERE epoch = 3) FROM elitea_runtime.security_signals`).Scan(&left, &current); err != nil {
		t.Fatal(err)
	}
	if left != 0 || current != partitions*2 {
		t.Fatalf("%d expired rows left, %d current rows (want 0 and %d)", left, current, partitions*2)
	}
}

// An epoch with no row left (another replica finished it after the scan)
// costs no batch and is not counted as deleted; an epoch whose rows are an
// exact multiple of the batch size is counted once and its empty last look
// costs no batch.
func TestEmptyEpochIsNeitherABatchNorADeletion(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	insertEpoch(t, pool, "14", 2, 10, ago(500))
	setHead(t, pool, "14", 3, 0, nil)
	sweeper := newSweeper(t, pool, nil, Config{BatchSize: 5})

	var stats Stats
	outcome, err := sweeper.deleteEpoch(ctx, Epoch{Partition: "14", Epoch: 1}, false, &stats)
	if err != nil || outcome != epochEmpty || stats.Batches != 0 || stats.Deleted != 0 {
		t.Fatalf("empty epoch: outcome %v stats %+v err %v", outcome, stats, err)
	}
	got, err := sweeper.Sweep(ctx)
	if err != nil || got.Deleted != 10 || got.Batches != 2 || got.Epochs != 1 || !got.Drained {
		t.Fatalf("exact multiple: %+v %v", got, err)
	}
}

// The reader of this class reads the platform row saved or not.
func TestPlatformReaderReadsTheUnsavedSeed(t *testing.T) {
	_, pool := newLedgerDB(t)
	d, err := retentionpolicy.NewPlatformReader(pool, retentionpolicy.ClassSecuritySignal)(context.Background())
	if err != nil || !d.Set || d.MaxAgeDays == nil || *d.MaxAgeDays != 400 {
		t.Fatalf("decision %+v err %v", d, err)
	}
	// The audit reader still ignores an unsaved row.
	d, err = retentionpolicy.NewReader(pool, retentionpolicy.ClassSecuritySignal)(context.Background())
	if err != nil || d.Set {
		t.Fatalf("NewReader decision %+v err %v", d, err)
	}
}

// The reviews of an expired epoch's rows (elitea-main's shared 0361, E5.5a)
// go with the rows: a note left behind would outlive retention, and erasure
// finds a review only through its ledger row. A kept epoch keeps its
// reviews.
func TestSweepDeletesTheReviewsOfTheExpiredRows(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	applyFile(t, pool, reviewsMigration)
	insertEpoch(t, pool, "7", 1, 6, ago(500))
	head := insertEpoch(t, pool, "7", 2, 3, ago(10))
	setHead(t, pool, "7", 2, 3, head)
	exec(t, pool, `INSERT INTO elitea_runtime.security_signal_reviews (signal_id, state, note)
SELECT id, 'acknowledged', 'a note' FROM elitea_runtime.security_signals WHERE partition = '7'`)

	stats, err := newSweeper(t, pool, nil, Config{BatchSize: 4}).Sweep(ctx)
	if err != nil || stats.Deleted != 6 {
		t.Fatalf("Sweep: %+v %v", stats, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_reviews AS r
 WHERE NOT EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s WHERE s.id = r.signal_id)`); n != 0 {
		t.Fatalf("%d reviews of deleted rows were kept", n)
	}
	kept := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signals WHERE partition = '7'`)
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_reviews`); kept == 0 || n != kept {
		t.Fatalf("%d reviews left, want the kept rows' %d", n, kept)
	}
}
