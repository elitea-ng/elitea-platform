package securitysignalretention

// Deletion of a deleted project's signal partition (elitea-main shared 0309,
// issue 2562, ADR-0058 E0.16a) against a real PostgreSQL holding the REAL
// elitea-main tables: the project deletion journal (0161), the ledger and
// its holds, the windows and references (0296), the counters (0298) and
// the delete functions (0309). centry.project is a stand-in with its id
// column (the corpus' own table needs the whole tenant bootstrap); the
// reviews table (E5.5a) is a stand-in with its contract column signal_id.

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/retentionpolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/testpg"
)

// projectDeletionFiles are the migrations after migrationFiles.
var projectDeletionFiles = []string{
	"0161_project_deletions_journal.sql",
	"0296_security_signal_coalescing.sql",
	"0298_security_signal_rule_counters.sql",
	"0309_security_signal_project_deletion.sql",
}

// newProjectDB builds the ledger database with the project deletion tables;
// skip lists migrations to leave out (a corpus without the counters).
func newProjectDB(t *testing.T, skip ...string) *pgxpool.Pool {
	t.Helper()
	_, pool := newLedgerDBWith(t, migrationFiles)
	if _, err := pool.Exec(context.Background(), `
CREATE SCHEMA IF NOT EXISTS centry;
CREATE TABLE IF NOT EXISTS centry.project (id bigint PRIMARY KEY, name text)`); err != nil {
		t.Fatalf("project stand-in: %v", err)
	}
	for _, name := range projectDeletionFiles {
		skipped := false
		for _, s := range skip {
			skipped = skipped || s == name
		}
		if !skipped {
			applyFile(t, pool, name)
		}
	}
	// The GUID form of the partitions comes last (the windows' check is from 0296).
	convertCatalog(t, pool)
	// The upgrade puts the foreign keys back; the short form of the tests drops them.
	exec(t, pool, `ALTER TABLE elitea_runtime.security_signal_references
  ADD FOREIGN KEY (window_id) REFERENCES elitea_runtime.security_signal_windows (id) ON DELETE CASCADE`)
	return pool
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// recordDeletion is the deciding transaction of Deprovision: the project
// row goes and the journal row is written.
func recordDeletion(t *testing.T, pool *pgxpool.Pool, project string) {
	t.Helper()
	exec(t, pool, `DELETE FROM centry.project WHERE id = $1`, project)
	exec(t, pool, `INSERT INTO centry.project_deletions (project_id, cleanup) VALUES ($1, '{}')
ON CONFLICT (project_id) DO UPDATE SET completed_at = NULL`, project)
}

func createProject(t *testing.T, pool *pgxpool.Pool, project string) {
	t.Helper()
	exec(t, pool, `INSERT INTO centry.project (id) VALUES ($1) ON CONFLICT DO NOTHING`, project)
}

// reviewsMigration is elitea-main's shared migration of the signal reviews
// table (E5.5a, issue 2407).
const reviewsMigration = "0361_security_signal_reviews.sql"

// createReviewsStandIn applies the real reviews table of shared 0361.
func createReviewsStandIn(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	applyFile(t, pool, reviewsMigration)
	if err := testpg.RetypeIDColumns(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
}

// fillPartition gives a partition epochs 1..n (each 3 rows, the last open
// and young), a head, a window with a reference, a reference to its first
// signal, a counter and, when reviews, a review of every signal.
func fillPartition(t *testing.T, pool *pgxpool.Pool, partition string, epochs int, reviews bool, keys map[int64][]holdKey) {
	t.Helper()
	var head []byte
	for e := int64(1); e <= int64(epochs); e++ {
		head = insertEpochKeyed(t, pool, partition, e, 3, ago(int(epochs)-int(e)+1), keys[e])
	}
	setHead(t, pool, partition, int64(epochs), 3, head)
	_, _, project := partitionProject(t, partition)
	if project == nil {
		project = partition // the platform: the nil GUID
	}
	var windowID uuid.UUID
	if err := pool.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.security_signal_windows
    (window_key, window_start, window_end, partition, project_id, signal_type, first_event_id, first_seen, last_seen)
VALUES ($1, now() - interval '1 hour', now(), $2, $3, 'access.authz_denied', gen_random_uuid(), now(), now())
RETURNING id`, "key-"+partition, partition, project).Scan(&windowID); err != nil {
		t.Fatalf("window: %v", err)
	}
	exec(t, pool, `INSERT INTO elitea_runtime.security_signal_references (reference, window_id, created_at) VALUES (gen_random_uuid(), $1, now())`, windowID)
	exec(t, pool, `
INSERT INTO elitea_runtime.security_signal_references (reference, signal_id, created_at)
SELECT gen_random_uuid(), id, now() FROM elitea_runtime.security_signals WHERE partition = $1 ORDER BY id LIMIT 1`, partition)
	exec(t, pool, `
INSERT INTO elitea_runtime.security_signal_counters (rule_id, group_key, member_id, project_id, first_seen, last_seen, event_id)
VALUES ('rule.test', repeat('a', 64), $1, $2, now(), now(), $3)`, "m-"+partition, project, uuid.NewString())
	if reviews {
		exec(t, pool, `INSERT INTO elitea_runtime.security_signal_reviews (signal_id, project_id, state, note)
SELECT id, nullif(project_guid, '00000000-0000-0000-0000-000000000000'::uuid), 'acknowledged', 'seen' FROM elitea_runtime.security_signals WHERE partition = $1`, partition)
	}
}

// partitionState counts what a partition holds.
type partitionState struct {
	rows, heads, windows, windowRefs, signalRefs, counters, reviews int
}

func stateOf(t *testing.T, pool *pgxpool.Pool, partition string, reviews bool) partitionState {
	t.Helper()
	s := partitionState{
		rows:     count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signals WHERE partition = $1`, partition),
		heads:    count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_heads WHERE partition = $1`, partition),
		windows:  count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_windows WHERE partition = $1`, partition),
		counters: count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_counters WHERE project_id = $1::uuid`, partition),
		windowRefs: count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_references AS r
  JOIN elitea_runtime.security_signal_windows AS w ON w.id = r.window_id WHERE w.partition = $1`, partition),
		signalRefs: count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_references AS r
  JOIN elitea_runtime.security_signals AS s ON s.id = r.signal_id WHERE s.partition = $1`, partition),
	}
	if reviews {
		s.reviews = count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_reviews AS r
 WHERE r.signal_id IN (SELECT id FROM elitea_runtime.security_signals WHERE partition = $1)`, partition)
	}
	return s
}

func totalReferences(t *testing.T, pool *pgxpool.Pool) int {
	return count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_references`)
}

// After a project is deleted (journal row present, project row gone) a
// sweep removes every ledger row of its partition, including the rows of
// its open, unexpired epoch, then its windows, references, counters,
// reviews and head, and nothing of another project's partition or of the
// platform partition.
func TestProjectDeletionRemovesItsPartitionOnly(t *testing.T) {
	pool := newProjectDB(t)
	ctx := context.Background()
	createReviewsStandIn(t, pool)
	createProject(t, pool, gp(8))
	for _, p := range []string{gp(7), gp(8), nilPartition} {
		fillPartition(t, pool, p, 3, true, nil)
	}
	before8, before0 := stateOf(t, pool, gp(8), true), stateOf(t, pool, gp(0), true)
	recordDeletion(t, pool, gp(7))

	stats, err := newSweeper(t, pool, nil, Config{BatchSize: 2}).SweepProjects(ctx)
	if err != nil {
		t.Fatalf("SweepProjects: %v", err)
	}
	if stats.Partitions != 1 || stats.Rows != 9 || stats.Windows != 1 || stats.Counters != 1 || stats.Heads != 1 || stats.Pinned != 0 {
		t.Fatalf("stats %+v", stats)
	}
	if got := stateOf(t, pool, gp(7), true); got != (partitionState{}) {
		t.Fatalf("the deleted project's partition kept %+v", got)
	}
	if count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_reviews AS r
 WHERE NOT EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s WHERE s.id = r.signal_id)`) != 0 {
		t.Fatal("the reviews of the deleted rows were kept")
	}
	if got := stateOf(t, pool, gp(8), true); got != before8 {
		t.Fatalf("another project's partition changed: %+v, was %+v", got, before8)
	}
	if got := stateOf(t, pool, gp(0), true); got != before0 {
		t.Fatalf("the platform partition changed: %+v, was %+v", got, before0)
	}
	if totalReferences(t, pool) != 4 {
		t.Fatalf("references: %d, want the 4 of the other two partitions", totalReferences(t, pool))
	}
	again, err := newSweeper(t, pool, nil, Config{}).SweepProjects(ctx)
	if err != nil || again.Rows != 0 || again.Partitions != 0 {
		t.Fatalf("second pass: %+v %v", again, err)
	}
}

// The trigger is the second lock: a direct DELETE of the same rows (or of
// the head) without the journal row is refused, and so is one for a project
// whose row still exists. With the journal row and no project row it is
// admitted.
func TestADirectDeleteWithoutTheDeletionRecordIsRefused(t *testing.T) {
	pool := newProjectDB(t)
	ctx := context.Background()
	fillPartition(t, pool, gp(7), 2, false, nil)
	tryDelete := func() (rows, head error) {
		_, rows = pool.Exec(ctx, `DELETE FROM elitea_runtime.security_signals WHERE partition = $1`, gp(7))
		_, head = pool.Exec(ctx, `DELETE FROM elitea_runtime.security_signal_heads WHERE partition = $1`, gp(7))
		return rows, head
	}
	if rows, head := tryDelete(); rows == nil || head == nil {
		t.Fatalf("no journal row: delete admitted (rows %v, head %v)", rows, head)
	}
	createProject(t, pool, gp(7))
	exec(t, pool, `INSERT INTO centry.project_deletions (project_id, cleanup) VALUES ($1, '{}')`, gp(7))
	if rows, head := tryDelete(); rows == nil || head == nil {
		t.Fatalf("the project row exists: delete admitted (rows %v, head %v)", rows, head)
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signals WHERE partition = $1`, gp(7)); n != 6 {
		t.Fatalf("rows after the refused deletes: %d", n)
	}
	exec(t, pool, `DELETE FROM centry.project WHERE id = $1`, gp(7))
	if _, head := tryDelete(); head != nil {
		// The rows went first in tryDelete, so the head is admitted too.
		t.Fatalf("a recorded deletion: head refused: %v", head)
	}
	if got := stateOf(t, pool, gp(7), false); got.rows != 0 || got.heads != 0 {
		t.Fatalf("a recorded deletion: %+v", got)
	}
}

// With an active project hold the partition is kept whole (rows, head,
// windows, counters); after the release the next sweep deletes it.
func TestAProjectHoldKeepsThePartitionUntilTheRelease(t *testing.T) {
	pool := newProjectDB(t)
	ctx := context.Background()
	fillPartition(t, pool, gp(7), 3, false, nil)
	recordDeletion(t, pool, gp(7))
	hold := placeProjectHold(t, pool, gp(7))
	before := stateOf(t, pool, gp(7), false)

	stats, err := newSweeper(t, pool, nil, Config{}).SweepProjects(ctx)
	if err != nil || stats.Rows != 0 || stats.Pinned != 3 || stats.Partitions != 0 {
		t.Fatalf("sweep with the hold: %+v %v", stats, err)
	}
	if got := stateOf(t, pool, gp(7), false); got != before {
		t.Fatalf("a held partition changed: %+v, was %+v", got, before)
	}
	releaseHold(t, pool, hold)
	after, err := newSweeper(t, pool, nil, Config{}).SweepProjects(ctx)
	if err != nil || after.Rows != 9 || after.Partitions != 1 {
		t.Fatalf("sweep after the release: %+v %v", after, err)
	}
	if got := stateOf(t, pool, gp(7), false); got != (partitionState{}) {
		t.Fatalf("after the release the partition kept %+v", got)
	}
}

// A user hold that pins one epoch keeps that epoch, the next epoch's signed
// link, the head, the windows, the counters and the reviews of the held
// rows; the other rows go. After the release the next sweep deletes the
// rest.
func TestAPartlyHeldPartitionKeepsItsHeadAndSideRows(t *testing.T) {
	pool := newProjectDB(t)
	ctx := context.Background()
	createReviewsStandIn(t, pool)
	issueSubject(t, pool)
	fillPartition(t, pool, gp(7), 3, true, map[int64][]holdKey{
		2: heldRow(2),
		3: {{seq: 1, column: "signal_type", value: "chain.epoch_link"}},
	})
	recordDeletion(t, pool, gp(7))
	hold := placeHold(t, pool, "user", 0, 0, heldUserID)

	stats, err := newSweeper(t, pool, nil, Config{BatchSize: 2}).SweepProjects(ctx)
	if err != nil || stats.Pinned != 1 || stats.Rows != 3+2 || stats.Partitions != 0 || stats.Heads != 0 {
		t.Fatalf("sweep with the user hold: %+v %v", stats, err)
	}
	if rowsOf(t, pool, gp(7), 1) != 0 || rowsOf(t, pool, gp(7), 2) != 3 {
		t.Fatal("epoch 1 was kept or the held epoch 2 was touched")
	}
	if seqs := epochRows(t, pool, gp(7), 3); len(seqs) != 1 || seqs[0] != 1 {
		t.Fatalf("epoch 3 kept %v, want only its link", seqs)
	}
	got := stateOf(t, pool, gp(7), true)
	if got.heads != 1 || got.windows != 1 || got.windowRefs != 1 || got.counters != 1 || got.reviews != 4 {
		t.Fatalf("a partly held partition lost its head, windows, counters or held reviews: %+v", got)
	}
	if n, ok := prefixVerifies(t, pool, gp(7), 2); !ok || n != 3 {
		t.Fatalf("the held epoch does not verify: %d %v", n, ok)
	}

	releaseHold(t, pool, hold)
	after, err := newSweeper(t, pool, nil, Config{}).SweepProjects(ctx)
	if err != nil || after.Partitions != 1 || after.Rows != 4 {
		t.Fatalf("sweep after the release: %+v %v", after, err)
	}
	if got := stateOf(t, pool, gp(7), true); got != (partitionState{}) {
		t.Fatalf("after the release the partition kept %+v", got)
	}
}

// A project created again with the same id (its row present, whether the
// journal row is complete or was reopened) is never swept.
func TestARecreatedProjectIsNotSwept(t *testing.T) {
	pool := newProjectDB(t)
	ctx := context.Background()
	fillPartition(t, pool, gp(7), 2, false, nil)
	recordDeletion(t, pool, gp(7))
	exec(t, pool, `UPDATE centry.project_deletions SET completed_at = now() WHERE project_id = $1`, gp(7))
	createProject(t, pool, gp(7))
	before := stateOf(t, pool, gp(7), false)
	for name, edit := range map[string]string{
		"journal complete": ``,
		"journal reopened": `UPDATE centry.project_deletions SET completed_at = NULL WHERE project_id = '` + gp(7) + `'`,
	} {
		if edit != "" {
			exec(t, pool, edit)
		}
		stats, err := newSweeper(t, pool, nil, Config{}).SweepProjects(ctx)
		if err != nil || stats.Rows != 0 || stats.Partitions != 0 {
			t.Fatalf("%s: %+v %v", name, stats, err)
		}
		if got := stateOf(t, pool, gp(7), false); got != before {
			t.Fatalf("%s: the recreated project's partition changed: %+v", name, got)
		}
	}
}

// The pass does not fail when the counters or the reviews table does not
// exist.
func TestProjectDeletionWithoutCountersOrReviews(t *testing.T) {
	pool := newProjectDB(t, "0298_security_signal_rule_counters.sql")
	ctx := context.Background()
	insertEpoch(t, pool, gp(7), 1, 3, ago(2))
	head := insertEpoch(t, pool, gp(7), 2, 2, ago(1))
	setHead(t, pool, gp(7), 2, 2, head)
	recordDeletion(t, pool, gp(7))
	stats, err := newSweeper(t, pool, nil, Config{}).SweepProjects(ctx)
	if err != nil || stats.Rows != 5 || stats.Partitions != 1 || stats.Counters != 0 {
		t.Fatalf("SweepProjects without counters and reviews: %+v %v", stats, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_heads WHERE partition = $1`, gp(7)); n != 0 {
		t.Fatalf("head kept: %d", n)
	}
}

// Keep forever (the retention policy) stops neither the project deletion
// nor the erasure completion: Pass runs both. A maintenance window stops
// both.
func TestKeepForeverDoesNotStopTheProjectAndErasurePasses(t *testing.T) {
	pool := newProjectDB(t)
	ctx := context.Background()
	fillPartition(t, pool, gp(7), 2, false, nil)
	recordDeletion(t, pool, gp(7))
	issueSubject(t, pool)
	exec(t, pool, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, heldUserID)

	keepForever := func(context.Context) (retentionpolicy.Decision, error) {
		return retentionpolicy.Decision{Set: true}, nil
	}
	closed, err := New(pool, closedGate, keepForever, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := closed.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signals WHERE partition = $1`, gp(7)) != 6 ||
		count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_subjects`) != 1 {
		t.Fatal("a maintenance window did not stop the passes")
	}

	s := newSweeper(t, pool, keepForever, Config{})
	if _, err := s.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got := stateOf(t, pool, gp(7), false); got != (partitionState{}) {
		t.Fatalf("keep forever stopped the project deletion: %+v", got)
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_subjects`); n != 0 {
		t.Fatalf("keep forever stopped the erasure completion: %d mapping rows", n)
	}
}

// One partition whose deletion keeps failing never holds back the others:
// the pass deletes them and returns the error.
func TestAFailingPartitionDoesNotBlockTheOthers(t *testing.T) {
	pool := newProjectDB(t)
	ctx := context.Background()
	fillPartition(t, pool, gp(5), 2, false, nil)
	fillPartition(t, pool, gp(6), 2, false, nil)
	recordDeletion(t, pool, gp(5))
	recordDeletion(t, pool, gp(6))
	exec(t, pool, `
CREATE FUNCTION refuse_partition_five() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'refused for the test'; END $$;
CREATE TRIGGER refuse_partition_five BEFORE DELETE ON elitea_runtime.security_signals
    FOR EACH ROW WHEN (OLD.partition = '`+gp(5)+`') EXECUTE FUNCTION refuse_partition_five()`)

	stats, err := newSweeper(t, pool, nil, Config{}).SweepProjects(ctx)
	if err == nil || stats.Failed != 1 || stats.Partitions != 1 {
		t.Fatalf("a failing partition: %+v %v", stats, err)
	}
	if got := stateOf(t, pool, gp(6), false); got != (partitionState{}) {
		t.Fatalf("the partition after the failing one kept %+v", got)
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signals WHERE partition = $1`, gp(5)); n != 6 {
		t.Fatalf("the failing partition: %d rows", n)
	}
}

// Deleted partitions a project hold keeps are read a page at a time, so
// more of them than one page never crowd out a deleted partition after
// them.
func TestHeldPartitionsDoNotCrowdOutTheOthers(t *testing.T) {
	pool := newProjectDB(t)
	ctx := context.Background()
	held := candidatesPerScan + 5
	exec(t, pool, `
INSERT INTO elitea_runtime.security_signals
    (partition, epoch, partition_seq, event_id, project_id, project_guid, signal_type, category, severity,
     occurred_at, canonical, prev_hash, hash, recorded_at)
SELECT p.guid::text, 1, 1, gen_random_uuid(), NULL, p.guid, 'access.authz_denied', 'access', 'low', now(),
       convert_to('{"n":' || g || '}', 'UTF8'), decode(repeat('00', 32), 'hex'),
       sha256(decode(repeat('00', 32), 'hex') || convert_to('{"n":' || g || '}', 'UTF8')), now()
  FROM generate_series(1, $1) AS g CROSS JOIN LATERAL (SELECT ('00000000-0000-4000-8000-' || lpad(to_hex(g), 12, '0'))::uuid AS guid) AS p`, held)
	exec(t, pool, `
INSERT INTO elitea_runtime.security_signal_heads (partition, epoch, last_seq, last_hash)
SELECT partition, 1, 1, hash FROM elitea_runtime.security_signals WHERE partition_seq = 1`)
	exec(t, pool, `INSERT INTO centry.project_deletions (project_id, cleanup) SELECT ('00000000-0000-4000-8000-' || lpad(to_hex(g), 12, '0'))::uuid, '{}' FROM generate_series(1, $1) AS g`, held)
	exec(t, pool, `
INSERT INTO elitea_runtime.legal_holds (scope, project_guid, reason, created_by)
SELECT 'project', ('00000000-0000-4000-8000-' || lpad(to_hex(g), 12, '0'))::uuid, 'matter', '00000000-0000-0000-0000-000000000001' FROM generate_series(1, $1) AS g`, held)
	fillPartition(t, pool, gp(900), 2, false, nil)
	recordDeletion(t, pool, gp(900))

	stats, err := newSweeper(t, pool, nil, Config{}).SweepProjects(ctx)
	if err != nil || stats.Partitions != 1 || stats.Pinned != held {
		t.Fatalf("SweepProjects: %+v %v", stats, err)
	}
	if got := stateOf(t, pool, gp(900), false); got != (partitionState{}) {
		t.Fatalf("the partition after the held ones kept %+v", got)
	}
}

// Config.Hold (the export wait, E4.9) holds a deleted project's epochs as
// it holds expired ones, and with them the partition's rest.
func TestTheExportHoldKeepsADeletedProjectsEpochs(t *testing.T) {
	pool := newProjectDB(t)
	ctx := context.Background()
	fillPartition(t, pool, gp(7), 2, false, nil)
	recordDeletion(t, pool, gp(7))
	hold := func(_ context.Context, e Epoch) (bool, error) { return e.Partition == gp(7) && e.Epoch == 2, nil }
	stats, err := newSweeper(t, pool, nil, Config{Hold: hold}).SweepProjects(ctx)
	if err != nil || stats.Held != 1 || stats.Rows != 3 || stats.Partitions != 0 {
		t.Fatalf("SweepProjects with the export hold: %+v %v", stats, err)
	}
	if got := stateOf(t, pool, gp(7), false); got.rows != 3 || got.heads != 1 || got.windows != 1 || got.counters != 1 {
		t.Fatalf("the held epoch's partition: %+v", got)
	}
}
