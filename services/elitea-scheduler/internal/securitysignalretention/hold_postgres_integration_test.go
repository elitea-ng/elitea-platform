package securitysignalretention

// Legal holds pin ledger epochs (elitea-main shared 0308, issue 2333,
// ADR-0058 E0.7c) against a real PostgreSQL holding the REAL elitea-main
// tables (sweeper_postgres_integration_test.go builds them): the sweeper's
// restated SQL runs against the migrated schema, and a hold is a row of
// elitea_runtime.legal_holds as Main writes it. Ages are chosen
// recorded_at values: no clock, no sleep.

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/retentionpolicy"
)

const heldSurrogate = "0b6a1f3e-58c2-4d71-9e4a-2f7c3d8b1a60"

var heldUserID = objectids.UserIDFromTestNumber(9001)

func issueSubject(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.security_signal_subjects (user_id, surrogate) VALUES ($1, $2)`, heldUserID, heldSurrogate); err != nil {
		t.Fatalf("issue subject: %v", err)
	}
}

// placeHold writes an active hold as Main's retention repository does.
func placeHold(t *testing.T, pool *pgxpool.Pool, scope string, projectID, agentID int64, userID objectids.UserID) string {
	t.Helper()
	null := func(n int64) any {
		if n == 0 {
			return nil
		}
		return n
	}
	nullUser := func(u objectids.UserID) any {
		if u.IsZero() {
			return nil
		}
		return u
	}
	var id string
	if err := pool.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.legal_holds (scope, project_id, agent_id, user_guid, reason, created_by)
VALUES ($1, $2, $3, $4, 'matter 17', '00000000-0000-0000-0000-000000000001') RETURNING id::text`, scope, null(projectID), null(agentID), nullUser(userID)).Scan(&id); err != nil {
		t.Fatalf("place %s hold: %v", scope, err)
	}
	return id
}

// placeProjectHold writes an active project hold of a project after the switch:
// the project is named by its GUID (shared 0432).
func placeProjectHold(t *testing.T, pool *pgxpool.Pool, project string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.legal_holds (scope, project_guid, reason, created_by)
VALUES ('project', $1, 'matter 17', '00000000-0000-0000-0000-000000000001') RETURNING id::text`, project).Scan(&id); err != nil {
		t.Fatalf("place project hold: %v", err)
	}
	return id
}

func releaseHold(t *testing.T, pool *pgxpool.Pool, id string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = '00000000-0000-0000-0000-000000000001', release_reason = 'closed' WHERE id::text = $1`, id); err != nil {
		t.Fatalf("release hold: %v", err)
	}
}

// heldRow puts the held person's surrogate on row seq of an epoch.
func heldRow(seq int) []holdKey {
	return []holdKey{{seq: seq, column: "actor_surrogate", value: heldSurrogate}}
}

func rowsOf(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64) int {
	t.Helper()
	return len(epochRows(t, pool, partition, epoch))
}

// With a hold on a row in epoch 2 of a partition, a sweep prunes the expired
// epochs 1 and 3 and keeps epoch 2; after the release the next sweep
// deletes epoch 2.
func TestHoldKeepsItsEpochAndPrunesAroundIt(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	issueSubject(t, pool)
	insertEpoch(t, pool, "7", 1, 4, ago(700))
	insertEpochKeyed(t, pool, "7", 2, 5, ago(600), heldRow(3))
	insertEpoch(t, pool, "7", 3, 6, ago(500))
	head := insertEpoch(t, pool, "7", 4, 2, ago(1))
	setHead(t, pool, "7", 4, 2, head)
	hold := placeHold(t, pool, "user", 0, 0, heldUserID)

	stats, err := newSweeper(t, pool, nil, Config{BatchSize: 4}).Sweep(ctx)
	if err != nil || stats.Deleted != 4+6 || stats.Epochs != 2 || stats.Pinned != 1 || !stats.Drained {
		t.Fatalf("sweep with the hold: %+v %v", stats, err)
	}
	if rowsOf(t, pool, "7", 1) != 0 || rowsOf(t, pool, "7", 3) != 0 {
		t.Fatal("an expired epoch around the held one was kept")
	}
	if n, ok := prefixVerifies(t, pool, "7", 2); !ok || n != 5 {
		t.Fatalf("the held epoch: %d verifying rows, want all 5", n)
	}
	// Held, expired, closed: still never deleted on later passes.
	again, err := newSweeper(t, pool, nil, Config{}).Sweep(ctx)
	if err != nil || again.Deleted != 0 || again.Pinned != 1 {
		t.Fatalf("second sweep with the hold: %+v %v", again, err)
	}

	releaseHold(t, pool, hold)
	after, err := newSweeper(t, pool, nil, Config{}).Sweep(ctx)
	if err != nil || after.Deleted != 5 || after.Pinned != 0 || !after.Drained {
		t.Fatalf("sweep after the release: %+v %v", after, err)
	}
	if rowsOf(t, pool, "7", 2) != 0 || rowsOf(t, pool, "7", 4) != 2 {
		t.Fatal("after the release: the released epoch was kept or the current one was touched")
	}
}

// A project hold on project A pins no epoch of the platform partition or of
// project B. An agent hold pins only the epochs with a row of its agent.
func TestProjectHoldPinsOnlyItsProject(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	for _, p := range []string{"0", "21", "22"} {
		insertEpoch(t, pool, p, 1, 3, ago(700))
		insertEpoch(t, pool, p, 2, 3, ago(600))
		head := insertEpoch(t, pool, p, 3, 1, ago(1))
		setHead(t, pool, p, 3, 1, head)
	}
	// Project 23: agent 43 has a row in epoch 2 only.
	insertEpochKeyed(t, pool, "23", 1, 3, ago(700), []holdKey{{seq: 1, column: "agent_id", value: int64(42)}})
	insertEpochKeyed(t, pool, "23", 2, 3, ago(600), []holdKey{{seq: 2, column: "agent_id", value: int64(43)}})
	head := insertEpoch(t, pool, "23", 3, 1, ago(1))
	setHead(t, pool, "23", 3, 1, head)
	placeHold(t, pool, "project", 21, 0, objectids.UserID{})
	placeHold(t, pool, "agent", 23, 43, objectids.UserID{})
	// The same agent in another project pins nothing here.
	placeHold(t, pool, "agent", 22, 42, objectids.UserID{})

	stats, err := newSweeper(t, pool, nil, Config{}).Sweep(ctx)
	if err != nil || stats.Pinned != 3 || stats.Deleted != 3+3+3+3+3 {
		t.Fatalf("sweep: %+v %v", stats, err)
	}
	for _, c := range []struct {
		partition string
		epoch     int64
		rows      int
	}{{"0", 1, 0}, {"0", 2, 0}, {"22", 1, 0}, {"22", 2, 0}, {"21", 1, 3}, {"21", 2, 3}, {"23", 1, 0}, {"23", 2, 3}} {
		if got := rowsOf(t, pool, c.partition, c.epoch); got != c.rows {
			t.Errorf("partition %s epoch %d: %d rows, want %d", c.partition, c.epoch, got, c.rows)
		}
	}
}

// pinAfterFirstCommit is the sweeper's store with a hook that places a hold
// right after the first batch commits: a hold placed between two batches.
type pinAfterFirstCommit struct {
	*pgxpool.Pool
	place func()
	once  sync.Once
}

func (p *pinAfterFirstCommit) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &hookedTx{Tx: tx, after: func() { p.once.Do(p.place) }}, nil
}

type hookedTx struct {
	pgx.Tx
	after func()
}

func (h *hookedTx) Commit(ctx context.Context) error {
	if err := h.Tx.Commit(ctx); err != nil {
		return err
	}
	h.after()
	return nil
}

// A hold placed between two batches of an epoch stops its deletion with no
// error; what is left is a verifiable prefix, kept until the release.
func TestHoldPlacedBetweenBatchesStopsTheDeletion(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	insertEpochKeyed(t, pool, "31", 1, 10, ago(500), []holdKey{{seq: 1, column: "agent_id", value: int64(77)}})
	setHead(t, pool, "31", 2, 0, nil)
	var hold string
	store := &pinAfterFirstCommit{Pool: pool, place: func() { hold = placeHold(t, pool, "agent", 31, 77, objectids.UserID{}) }}
	s, err := New(store, openGate, retentionpolicy.NewPlatformReader(pool, retentionpolicy.ClassSecuritySignal), Config{BatchSize: 4}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := s.Sweep(ctx)
	if err != nil || stats.Deleted != 4 || stats.Batches != 1 || stats.Pinned != 1 || stats.Epochs != 0 {
		t.Fatalf("sweep: %+v %v", stats, err)
	}
	if n, ok := prefixVerifies(t, pool, "31", 1); !ok || n != 6 {
		t.Fatalf("the kept prefix: %d verifying rows, want 6", n)
	}
	releaseHold(t, pool, hold)
	after, err := newSweeper(t, pool, nil, Config{}).Sweep(ctx)
	if err != nil || after.Deleted != 6 || !after.Drained {
		t.Fatalf("after the release: %+v %v", after, err)
	}
}

// Two replicas sweeping at once around held epochs: every unheld expired
// row is deleted exactly once and no held row is deleted.
func TestHoldWithTwoReplicas(t *testing.T) {
	cfg, pool := newLedgerDB(t)
	ctx := context.Background()
	issueSubject(t, pool)
	const partitions, perEpoch = 8, 13
	for p := 1; p <= partitions; p++ {
		partition := strconv.Itoa(200 + p)
		insertEpoch(t, pool, partition, 1, perEpoch, ago(700))
		insertEpochKeyed(t, pool, partition, 2, perEpoch, ago(600), heldRow(perEpoch))
		insertEpoch(t, pool, partition, 3, perEpoch, ago(500))
		head := insertEpoch(t, pool, partition, 4, 1, ago(1))
		setHead(t, pool, partition, 4, 1, head)
	}
	placeHold(t, pool, "user", 0, 0, heldUserID)
	replicas := []*Sweeper{
		newSweeper(t, openPool(t, cfg), nil, Config{BatchSize: 5}),
		newSweeper(t, openPool(t, cfg), nil, Config{BatchSize: 5}),
	}
	var deleted atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, len(replicas))
	for _, r := range replicas {
		wg.Add(1)
		go func(r *Sweeper) {
			defer wg.Done()
			<-start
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
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("replica: %v", err)
	}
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
	var unheld, held int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE epoch IN (1, 3)), count(*) FILTER (WHERE epoch = 2)
  FROM elitea_runtime.security_signals`).Scan(&unheld, &held); err != nil {
		t.Fatal(err)
	}
	if unheld != 0 || held != partitions*perEpoch {
		t.Fatalf("%d unheld expired rows left, %d held rows (want 0 and %d)", unheld, held, partitions*perEpoch)
	}
}

// A database whose ledger has no pin test yet (shared 0308 not applied)
// deletes nothing: a scheduler ahead of the migration never deletes a held
// epoch.
func TestNoPinTestDeletesNothing(t *testing.T) {
	_, pool := newLedgerDBWith(t, migrationFiles[:len(migrationFiles)-1])
	insertEpoch(t, pool, "41", 1, 3, ago(700))
	setHead(t, pool, "41", 2, 0, nil)
	stats, err := newSweeper(t, pool, nil, Config{}).Sweep(context.Background())
	if err != nil || !stats.KeptForever || stats.Deleted != 0 {
		t.Fatalf("without 0308: %+v %v", stats, err)
	}
}

// linkFirst makes row 1 of an epoch its epoch link.
var linkFirst = holdKey{seq: 1, column: "signal_type", value: "chain.epoch_link"}

// The epoch right after a pinned one keeps its link (the record of the
// pinned epoch's last hash and length) while the pinned epoch is stored;
// its signals go. After the release the pinned epoch and then that link are
// deleted.
func TestLinkAfterAPinnedEpochIsKept(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	insertEpochKeyed(t, pool, "51", 1, 3, ago(700), []holdKey{{seq: 2, column: "agent_id", value: int64(5)}})
	insertEpochKeyed(t, pool, "51", 2, 4, ago(600), []holdKey{linkFirst})
	insertEpochKeyed(t, pool, "51", 3, 3, ago(500), []holdKey{linkFirst})
	head := insertEpochKeyed(t, pool, "51", 4, 2, ago(1), []holdKey{linkFirst})
	setHead(t, pool, "51", 4, 2, head)
	hold := placeHold(t, pool, "agent", 51, 5, objectids.UserID{})

	stats, err := newSweeper(t, pool, nil, Config{BatchSize: 2}).Sweep(ctx)
	if err != nil || stats.Deleted != 3+3 || stats.Epochs != 2 || stats.Pinned != 1 || !stats.Drained {
		t.Fatalf("sweep with the hold: %+v %v", stats, err)
	}
	if seqs := epochRows(t, pool, "51", 2); len(seqs) != 1 || seqs[0] != 1 {
		t.Fatalf("epoch 2 after the pinned epoch holds %v, want its link only", seqs)
	}
	if rowsOf(t, pool, "51", 1) != 3 || rowsOf(t, pool, "51", 3) != 0 {
		t.Fatal("the pinned epoch was touched, or epoch 3 was kept")
	}
	again, err := newSweeper(t, pool, nil, Config{}).Sweep(ctx)
	if err != nil || again.Deleted != 0 || again.Batches != 0 || !again.Drained {
		t.Fatalf("the kept link is not a candidate: %+v %v", again, err)
	}

	releaseHold(t, pool, hold)
	after, err := newSweeper(t, pool, nil, Config{}).Sweep(ctx)
	if err != nil || after.Deleted != 3+1 || !after.Drained {
		t.Fatalf("after the release: %+v %v", after, err)
	}
	if rowsOf(t, pool, "51", 1)+rowsOf(t, pool, "51", 2) != 0 || rowsOf(t, pool, "51", 4) != 2 {
		t.Fatal("after the release: the pinned epoch or its link was kept, or the current epoch was touched")
	}
}
