package securitysignalretention

// Completion of a deferred erasure (issue 2334, ADR-0058 E0.7d1) against a
// real PostgreSQL holding the REAL elitea-main tables: the subjects (0295),
// the ledger and its holds. elitea-main keeps a deleted person's mapping row
// erasure_pending while an active `user` hold names them, with the clear
// client keys of their rows; after the release the next sweep nulls the
// keys and deletes the row in one transaction.

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// addressedRow appends one row of partition 7 whose actor is the person
// surrogate, with a clear client key, and returns its id.
func addressedRow(t *testing.T, pool *pgxpool.Pool, epoch int64, surrogate, key string) int64 {
	t.Helper()
	canonical := []byte(fmt.Sprintf(`{"actor":{"type":"user","id":%q},"epoch":%d}`, surrogate, epoch))
	prev := make([]byte, 32)
	sum := sha256.Sum256(append(append([]byte{}, prev...), canonical...))
	var id int64
	if err := pool.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.security_signals
    (partition, epoch, partition_seq, event_id, project_id, signal_type, category, severity,
     occurred_at, canonical, prev_hash, hash, client_key)
VALUES ('7', $1, 1, $2::uuid, 7, 'access.authz_denied', 'access', 'low', now(), $3, $4, $5, $6)
RETURNING id`, epoch, uuid.NewString(), canonical, prev, sum[:], key).Scan(&id); err != nil {
		t.Fatalf("addressed row: %v", err)
	}
	return id
}

func keyOf(t *testing.T, pool *pgxpool.Pool, id int64) *string {
	t.Helper()
	var key *string
	if err := pool.QueryRow(context.Background(),
		`SELECT client_key FROM elitea_runtime.security_signals WHERE id = $1`, id).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

func pendingMapping(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID) (present, pending bool) {
	t.Helper()
	n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`, userID)
	if n == 0 {
		return false, false
	}
	return true, count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_subjects WHERE user_id = $1 AND erasure_pending`, userID) == 1
}

const liveSurrogate = "c4e2a9d0-1b3f-4a6e-8d57-6f1e0a2b3c94"

var liveUserID = objectids.UserIDFromTestNumber(9002)

// After the hold is released the next sweep deletes the mapping row and
// nulls the person's clear client keys with it; while another active user
// hold still names the person it keeps both. A live (not pending) mapping
// is never touched.
func TestAReleasedHoldLetsTheNextSweepDeleteTheMapping(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	issueSubject(t, pool)
	exec(t, pool, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, heldUserID)
	exec(t, pool, `INSERT INTO elitea_runtime.security_signal_subjects (user_id, surrogate) VALUES ($1, $2)`, liveUserID, liveSurrogate)
	held := addressedRow(t, pool, 1, heldSurrogate, "198.51.100.1")
	live := addressedRow(t, pool, 2, liveSurrogate, "198.51.100.2")
	first := placeHold(t, pool, "user", 0, 0, heldUserID)
	second := placeHold(t, pool, "user", 0, 0, heldUserID)
	placeHold(t, pool, "project", 7, 0, objectids.UserID{})

	sweep := func() ErasureStats {
		t.Helper()
		stats, err := newSweeper(t, pool, nil, Config{}).SweepErasurePending(ctx)
		if err != nil {
			t.Fatalf("SweepErasurePending: %v", err)
		}
		return stats
	}
	if stats := sweep(); stats.Erased != 0 {
		t.Fatalf("two active user holds: %+v", stats)
	}
	releaseHold(t, pool, first)
	if stats := sweep(); stats.Erased != 0 {
		t.Fatalf("one active user hold left: %+v", stats)
	}
	if present, pending := pendingMapping(t, pool, heldUserID); !present || !pending {
		t.Fatal("the mapping row went while a user hold still names the person")
	}
	if k := keyOf(t, pool, held); k == nil {
		t.Fatal("the client key went while a user hold still names the person")
	}

	releaseHold(t, pool, second)
	// A project hold does not keep the mapping row.
	if stats := sweep(); stats.Erased != 1 || stats.ClientKeys != 1 {
		t.Fatalf("after the last release: %+v", stats)
	}
	if present, _ := pendingMapping(t, pool, heldUserID); present {
		t.Fatal("the mapping row was kept after the last release")
	}
	if k := keyOf(t, pool, held); k != nil {
		t.Fatalf("the erased person's client key was kept: %s", *k)
	}
	if present, pending := pendingMapping(t, pool, liveUserID); !present || pending {
		t.Fatal("a live mapping was touched")
	}
	if k := keyOf(t, pool, live); k == nil {
		t.Fatal("a live person's client key was nulled")
	}
}

// The keys and the mapping row go in ONE transaction: when the delete
// fails the nulled keys roll back with it, and the next pass completes
// both.
func TestErasureCompletionIsOneTransaction(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	issueSubject(t, pool)
	exec(t, pool, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, heldUserID)
	row := addressedRow(t, pool, 1, heldSurrogate, "198.51.100.3")
	exec(t, pool, `
CREATE FUNCTION pg_temp_refuse() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'refused for the test'; END $$;
CREATE TRIGGER refuse_subject_delete BEFORE DELETE ON elitea_runtime.security_signal_subjects
    FOR EACH ROW EXECUTE FUNCTION pg_temp_refuse()`)

	if _, err := newSweeper(t, pool, nil, Config{}).SweepErasurePending(ctx); err == nil {
		t.Fatal("a failed mapping delete did not fail the pass")
	}
	if present, pending := pendingMapping(t, pool, heldUserID); !present || !pending {
		t.Fatal("the mapping row changed after a failed pass")
	}
	if k := keyOf(t, pool, row); k == nil || *k != "198.51.100.3" {
		t.Fatalf("the client key was nulled by a failed pass: %v", k)
	}

	exec(t, pool, `DROP TRIGGER refuse_subject_delete ON elitea_runtime.security_signal_subjects`)
	stats, err := newSweeper(t, pool, nil, Config{}).SweepErasurePending(ctx)
	if err != nil || stats.Erased != 1 || stats.ClientKeys != 1 {
		t.Fatalf("retry: %+v %v", stats, err)
	}
	if present, _ := pendingMapping(t, pool, heldUserID); present || keyOf(t, pool, row) != nil {
		t.Fatal("the retry did not complete the erasure")
	}
}

// One person whose erasure keeps failing never holds back the others, and
// the pass clears the triage notes written on a held person's signals.
func TestAFailingErasureDoesNotBlockTheOthersAndNotesAreCleared(t *testing.T) {
	_, pool := newLedgerDB(t)
	ctx := context.Background()
	// The reviews table of elitea-main's shared 0361 (E5.5a).
	applyFile(t, pool, reviewsMigration)
	issueSubject(t, pool) // heldUserID 9001
	exec(t, pool, `INSERT INTO elitea_runtime.security_signal_subjects (user_id, surrogate, erasure_pending) VALUES ($1, $2, true)`,
		liveUserID, liveSurrogate)
	exec(t, pool, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, heldUserID)
	addressedRow(t, pool, 1, heldSurrogate, "198.51.100.7")
	second := addressedRow(t, pool, 2, liveSurrogate, "198.51.100.8")
	exec(t, pool, `INSERT INTO elitea_runtime.security_signal_reviews (signal_id, state, note) VALUES ($1, 'acknowledged', 'written under the hold')`, second)
	exec(t, pool, `
CREATE FUNCTION refuse_first_subject() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'refused for the test'; END $$;
CREATE TRIGGER refuse_first_subject BEFORE DELETE ON elitea_runtime.security_signal_subjects
    FOR EACH ROW WHEN (OLD.user_id = '`+heldUserID.String()+`') EXECUTE FUNCTION refuse_first_subject()`)

	stats, err := newSweeper(t, pool, nil, Config{}).SweepErasurePending(ctx)
	if err == nil || stats.Failed != 1 || stats.Erased != 1 || stats.Notes != 1 {
		t.Fatalf("a failing erasure: %+v %v", stats, err)
	}
	if present, _ := pendingMapping(t, pool, liveUserID); present {
		t.Fatal("the person after the failing one was not erased")
	}
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_reviews WHERE note IS NOT NULL`); n != 0 {
		t.Fatal("a note written under the hold was kept")
	}
	if present, pending := pendingMapping(t, pool, heldUserID); !present || !pending {
		t.Fatal("the failing person's mapping changed")
	}
}
