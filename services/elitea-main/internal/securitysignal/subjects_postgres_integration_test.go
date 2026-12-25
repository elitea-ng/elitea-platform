package securitysignal

// Subject surrogates (shared migration 0295, issue #2327) against a real
// PostgreSQL. Uses the harness of ledger_postgres_integration_test.go; runs
// when ELITEA_TEST_DATABASE_URL is set and skips otherwise.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func surrogateFor(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID) string {
	t.Helper()
	var s string
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		s, err = SurrogateFor(context.Background(), tx, userID)
		return err
	}); err != nil {
		t.Fatalf("SurrogateFor(%s): %v", userID, err)
	}
	return s
}

func TestSurrogateForIsStableUnderConcurrencyAndDistinctPerUser(t *testing.T) {
	pool := newLedgerPool(t, 20)
	const callers = 16
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		got []string
	)
	start := make(chan struct{})
	for range callers {
		wg.Go(func() {
			<-start
			s := surrogateFor(t, pool, objectids.UserIDFromTestNumber(1001))
			mu.Lock()
			got = append(got, s)
			mu.Unlock()
		})
	}
	close(start)
	wg.Wait()
	if len(got) != callers {
		t.Fatalf("%d of %d callers returned", len(got), callers)
	}
	for _, s := range got {
		if s != got[0] {
			t.Fatalf("one user got two surrogates: %v", got)
		}
	}
	if !surrogateForm(got[0]) {
		t.Fatalf("surrogate %q is not in the uuid text form", got[0])
	}
	if again := surrogateFor(t, pool, objectids.UserIDFromTestNumber(1001)); again != got[0] {
		t.Fatalf("a later call gave another surrogate: %s, %s", again, got[0])
	}
	other := surrogateFor(t, pool, objectids.UserIDFromTestNumber(1002))
	if other == got[0] {
		t.Fatal("two users share a surrogate")
	}
	var rows int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.security_signal_subjects WHERE user_id IN ('00000000-0000-0000-0000-000000001001', '00000000-0000-0000-0000-000000001002')`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("mapping rows: %d %v", rows, err)
	}
	for _, id := range []objectids.UserID{{}, {}} {
		if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
			_, err := SurrogateFor(context.Background(), tx, id)
			return err
		}); !errors.Is(err, ErrInvalidUserID) {
			t.Fatalf("user id %s: %v", id, err)
		}
	}
}

func TestDeleteErasesTheMappingAndTheChainStillVerifies(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	s := surrogateFor(t, pool, objectids.UserIDFromTestNumber(2001))
	if id, err := UserFor(ctx, pool, s); err != nil || id != objectids.UserIDFromTestNumber(2001) {
		t.Fatalf("UserFor before erasure: %s %v", id, err)
	}
	entry := testEntry(5, 1)
	entry.Actor.ID = s
	entry.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: s}
	appender := NewAppender(nil)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := appender.Append(ctx, tx, entry); err != nil {
			return err
		}
		_, err := appender.Append(ctx, tx, testEntry(5, 2))
		return err
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return Delete(ctx, tx, objectids.UserIDFromTestNumber(2001)) }); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000005", 1); report.Break != nil || report.Checked != 2 {
		t.Fatalf("the chain does not verify after erasure: %+v %v", report, report.Break)
	}
	if _, err := UserFor(ctx, pool, s); !errors.Is(err, ErrSubjectNotFound) {
		t.Fatalf("UserFor after erasure: %v", err)
	}
	// The stored row still names the surrogate and nothing else of the user.
	var canonical []byte
	if err := pool.QueryRow(ctx, `SELECT canonical FROM elitea_runtime.security_signals WHERE event_id = $1::text::uuid`,
		entry.EventID).Scan(&canonical); err != nil {
		t.Fatal(err)
	}
	// The surrogate is random text and can hold the digits 2001 by chance, so the
	// number is looked for as a JSON value, not as a substring.
	if !strings.Contains(string(canonical), s) || strings.Contains(string(canonical), `"2001"`) || strings.Contains(string(canonical), `:2001`) {
		t.Fatalf("canonical form: %s", canonical)
	}
	// Deleting again, or a user with no row, is not an error.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return Delete(ctx, tx, objectids.UserIDFromTestNumber(2001)) }); err != nil {
		t.Fatalf("second Delete: %v", err)
	}
	// After erasure a new signal cannot name the old surrogate.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		e := testEntry(5, 3)
		e.Actor.ID = s
		_, err := appender.Append(ctx, tx, e)
		return err
	}); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("append naming an erased surrogate: %v", err)
	}
	// A returning user gets a new surrogate.
	if again := surrogateFor(t, pool, objectids.UserIDFromTestNumber(2001)); again == s {
		t.Fatal("an erased user got the old surrogate back")
	}
}

func TestAppendRefusesASurrogateTheTableDidNotIssue(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	appender := NewAppender(nil)
	for name, mutate := range map[string]func(*Entry){
		"actor":  func(e *Entry) { e.Actor.ID = uuid.NewString() },
		"author": func(e *Entry) { e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: uuid.NewString()} },
	} {
		e := testEntry(5, 1)
		mutate(&e)
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { _, err := appender.Append(ctx, tx, e); return err })
		if !errors.Is(err, ErrInvalidEntry) {
			t.Fatalf("%s not issued: %v", name, err)
		}
	}
}

func TestAnErasurePendingSubjectServesTheHoldOnly(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	s := surrogateFor(t, pool, objectids.UserIDFromTestNumber(3001))
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = '00000000-0000-0000-0000-000000003001'`); err != nil {
		t.Fatal(err)
	}
	if _, err := UserFor(ctx, pool, s); !errors.Is(err, ErrSubjectNotFound) {
		t.Fatalf("UserFor of an erasure-pending subject: %v", err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := SurrogateFor(ctx, tx, objectids.UserIDFromTestNumber(3001))
		return err
	}); !errors.Is(err, ErrSubjectErasurePending) {
		t.Fatalf("SurrogateFor of an erasure-pending subject: %v", err)
	}
	appender := NewAppender(nil)
	for name, mutate := range map[string]func(*Entry){
		"actor":  func(e *Entry) { e.Actor.ID = s },
		"author": func(e *Entry) { e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: s} },
	} {
		e := testEntry(5, 1)
		mutate(&e)
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { _, err := appender.Append(ctx, tx, e); return err })
		if !errors.Is(err, ErrSubjectErasurePending) || errors.Is(err, ErrInvalidEntry) {
			t.Fatalf("%s pending erasure: want the typed ErrSubjectErasurePending, got %v", name, err)
		}
	}
}

func TestTheSubjectMappingNeverChanges(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	surrogateFor(t, pool, objectids.UserIDFromTestNumber(4001))
	for _, stmt := range []string{
		`UPDATE elitea_runtime.security_signal_subjects SET surrogate = gen_random_uuid() WHERE user_id = '00000000-0000-0000-0000-000000004001'`,
		`UPDATE elitea_runtime.security_signal_subjects SET user_id = '00000000-0000-0000-0000-000000004002' WHERE user_id = '00000000-0000-0000-0000-000000004001'`,
	} {
		if _, err := pool.Exec(ctx, stmt); err == nil || !strings.Contains(err.Error(), "may not change") {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

func TestReplaceReviewerWithSurrogate(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
CREATE TABLE public.review_fixture (
    id bigserial PRIMARY KEY,
    reviewer_user_id uuid,
    reviewer_surrogate uuid
);
INSERT INTO public.review_fixture (reviewer_user_id) VALUES ('00000000-0000-0000-0000-000000005001'), ('00000000-0000-0000-0000-000000005001'), ('00000000-0000-0000-0000-000000005002'), ('00000000-0000-0000-0000-000000005001')`); err != nil {
		t.Fatal(err)
	}
	table := ReviewerColumns{Schema: "public", Table: "review_fixture", UserIDColumn: "reviewer_user_id", SurrogateColumn: "reviewer_surrogate"}
	var n int64
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		n, err = ReplaceReviewerWithSurrogate(ctx, tx, objectids.UserIDFromTestNumber(5001), table)
		return err
	}); err != nil {
		t.Fatalf("ReplaceReviewerWithSurrogate: %v", err)
	}
	if n != 3 {
		t.Fatalf("replaced %d rows, want 3", n)
	}
	s := surrogateFor(t, pool, objectids.UserIDFromTestNumber(5001))
	rows, err := pool.Query(ctx, `SELECT reviewer_user_id, reviewer_surrogate::text FROM public.review_fixture ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	type review struct {
		user      *objectids.UserID
		surrogate *string
	}
	var got []review
	for rows.Next() {
		var r review
		if err := rows.Scan(&r.user, &r.surrogate); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if rows.Err() != nil || len(got) != 4 {
		t.Fatalf("rows: %d %v", len(got), rows.Err())
	}
	for i, r := range got {
		if i == 2 {
			if r.user == nil || *r.user != objectids.UserIDFromTestNumber(5002) || r.surrogate != nil {
				t.Fatalf("another user's row changed: %+v", r)
			}
			continue
		}
		if r.user != nil || r.surrogate == nil || *r.surrogate != s {
			t.Fatalf("row %d not replaced: %+v", i, r)
		}
	}
}

// TestLedgerColumnsHoldNoPersonIdentity: the stored columns of the ledger,
// read from the database, are the known set and none names a person.
func TestLedgerColumnsHoldNoPersonIdentity(t *testing.T) {
	pool := newLedgerPool(t, 2)
	rows, err := pool.Query(context.Background(), `
SELECT column_name FROM information_schema.columns
 WHERE table_schema = 'elitea_runtime' AND table_name IN ('security_signals', 'security_signal_heads')
 ORDER BY column_name`)
	if err != nil {
		t.Fatal(err)
	}
	cols, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	// The legal hold keys of shared 0308 hold subject surrogates (uuids the
	// subjects table issued, never a user id) and agent (application) ids.
	// trace_id (shared 0323) is a W3C trace id: ingest keeps only 32 hex
	// digits (grammar.go TraceID, lower-cased), Append copies only such a
	// value and the column's CHECK refuses anything else, so it can hold no
	// user id or email (TestLedgerTraceIDRefusesAnythingButATraceID).
	// project_guid, agent_guid and actor_agent_guid (shared 0433) are uuid
	// columns, so they hold a GUID and nothing else; closed_to is text, but its
	// CHECK allows only the canonical GUID text.
	known := []string{
		"actor_agent_guid", "agent_guid", "closed_to", "project_guid",
		"actor_agent_id", "actor_surrogate", "agent_id", "author_surrogate",
		"canonical", "category", "client_key", "conversation_id", "epoch", "event_id", "execution_id", "hash",
		"id", "last_hash", "last_seq", "occurred_at", "partition", "partition_seq", "prev_hash", "project_id",
		"recorded_at", "severity", "signal_type", "target_surrogate", "trace_id", "updated_at",
	}
	for _, c := range cols {
		if forbiddenName.MatchString(c) {
			t.Errorf("ledger column %s can hold a person's identity", c)
		}
		if !slices.Contains(known, c) {
			t.Errorf("ledger column %s is new: add it to this list only if it cannot hold a user id or an email", c)
		}
	}
}

// blocksUntil runs op in the background, checks that it is still waiting
// after a short pause, runs release, and returns op's error.
func blocksUntil(t *testing.T, op func() error, release func()) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- op() }()
	select {
	case err := <-done:
		t.Fatalf("the operation did not wait for the other transaction: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the operation never finished")
		return nil
	}
}

// TestDeleteWaitsForAFirstUseInFlight: an erasure that runs while another
// transaction is creating the user's mapping waits for it and deletes the
// row it commits; it never reports success with the row left behind.
func TestDeleteWaitsForAFirstUseInFlight(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	if _, err := SurrogateFor(ctx, first, objectids.UserIDFromTestNumber(6001)); err != nil {
		t.Fatal(err)
	}
	err = blocksUntil(t, func() error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return Delete(ctx, tx, objectids.UserIDFromTestNumber(6001)) })
	}, func() {
		if err := first.Commit(ctx); err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signal_subjects WHERE user_id = '00000000-0000-0000-0000-000000006001'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("mapping rows after erasure: %d %v", rows, err)
	}
}

// TestAnAppendHoldsOffTheErasureMarker: while an append that names a
// surrogate is open, marking that subject erasure_pending waits for it, so
// no signal commits after the marker naming the subject.
func TestAnAppendHoldsOffTheErasureMarker(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	s := surrogateFor(t, pool, objectids.UserIDFromTestNumber(7001))
	appending, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = appending.Rollback(ctx) }()
	e := testEntry(5, 1)
	e.Actor.ID = s
	if _, err := NewAppender(nil).Append(ctx, appending, e); err != nil {
		t.Fatal(err)
	}
	err = blocksUntil(t, func() error {
		_, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = '00000000-0000-0000-0000-000000007001'`)
		return err
	}, func() {
		if err := appending.Commit(ctx); err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Fatalf("marking the subject: %v", err)
	}
}
