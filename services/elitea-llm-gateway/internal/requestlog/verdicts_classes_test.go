package requestlog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// The error classes of the verdict write (#2342 review): a server answer is a
// rolled-back statement, a pre-send error sent nothing, anything else may
// have committed.

type preSendError struct{}

func (preSendError) Error() string     { return "dial tcp: connection refused" }
func (preSendError) SafeToRetry() bool { return true }

func TestClassifyVerdictErrorSortsEveryClass(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want verdictErrorClass
	}{
		{"invalid data (22021)", &pgconn.PgError{Code: "22021"}, verdictErrorPermanent},
		{"unique violation (23505)", &pgconn.PgError{Code: "23505"}, verdictErrorPermanent},
		{"other statement error (42804)", &pgconn.PgError{Code: "42804"}, verdictErrorPermanent},
		{"missing table (42P01)", &pgconn.PgError{Code: "42P01"}, verdictErrorTransient},
		{"missing id column (42703)", &pgconn.PgError{Code: "42703", Message: `column "event_id" does not exist`}, verdictErrorTransient},
		{"serialization (40001)", &pgconn.PgError{Code: "40001"}, verdictErrorTransient},
		{"too many connections (53300)", &pgconn.PgError{Code: "53300"}, verdictErrorTransient},
		{"admin shutdown (57P01)", &pgconn.PgError{Code: "57P01"}, verdictErrorTransient},
		{"wrapped server answer", fmt.Errorf("write: %w", &pgconn.PgError{Code: "23502"}), verdictErrorPermanent},
		{"nothing sent", fmt.Errorf("write: %w", preSendError{}), verdictErrorTransient},
		{"connection reset after send", errors.New("connection reset by peer"), verdictErrorUnknown},
		{"unexpected EOF", io.ErrUnexpectedEOF, verdictErrorUnknown},
		{"deadline while running", context.DeadlineExceeded, verdictErrorUnknown},
	}
	for _, tc := range cases {
		if got := classifyVerdictError(tc.err); got != tc.want {
			t.Errorf("%s: class = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// poisonExecer refuses, with a permanent data error, every verdict INSERT
// that carries the row whose findings equal poison; other INSERTs succeed.
type poisonExecer struct {
	scriptedExecer
	poison int
}

func (p *poisonExecer) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "guardrail_verdicts") {
		for i := 13; i < len(args); i += verdictColumnsPerRow {
			if args[i] == p.poison {
				p.calls++
				return pgconn.CommandTag{}, &pgconn.PgError{Code: "22021"}
			}
		}
	}
	return p.scriptedExecer.Exec(ctx, sql, args...)
}

func TestAPermanentlyRefusedVerdictIsDroppedAndTheRestAreWritten(t *testing.T) {
	db := &poisonExecer{poison: 7}
	store := quickStore(db)
	waited := false
	store.sleep = func(context.Context, time.Duration) { waited = true }
	before := VerdictWriteFailures()
	// Two chunks: the poison row is in the first, so the second must not wait.
	if err := store.WriteBatch(context.Background(), []Record{verdictRecord(maxVerdictsPerBatch + 10)}); err != nil {
		t.Fatal(err)
	}
	if got := VerdictWriteFailures() - before; got != 1 {
		t.Fatalf("dropped = %d, want only the refused row", got)
	}
	if db.acceptedRows() != maxVerdictsPerBatch+9 || len(store.pendingVerdicts) != 0 || waited {
		t.Fatalf("written = %d, held = %d, waited = %v; want every other row written, nothing held, no retry",
			db.acceptedRows(), len(store.pendingVerdicts), waited)
	}
	// The queue is not blocked: the next batch writes at once.
	if err := store.WriteBatch(context.Background(), []Record{verdictRecord(1)}); err != nil {
		t.Fatal(err)
	}
	if db.acceptedRows() != maxVerdictsPerBatch+10 {
		t.Fatalf("written = %d after the next batch", db.acceptedRows())
	}
}

// committedThenResetExecer commits the first verdict INSERT and then reports a
// connection reset, the unknown outcome a retry can duplicate.
type committedThenResetExecer struct{ scriptedExecer }

func (c *committedThenResetExecer) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := c.scriptedExecer.Exec(ctx, sql, args...)
	if strings.Contains(sql, "guardrail_verdicts") && c.calls == 1 {
		return tag, errors.New("read tcp: connection reset by peer")
	}
	return tag, err
}

func TestAnUnknownOutcomeIsRetriedAndADuplicateKeepsItsEventID(t *testing.T) {
	db := &committedThenResetExecer{}
	before := verdictUnknownOutcome.Value()
	record := verdictRecord(1)
	record.Guardrails[0].EventID = [16]byte{9}
	if err := quickStore(db).WriteBatch(context.Background(), []Record{record}); err != nil {
		t.Fatal(err)
	}
	if got := verdictUnknownOutcome.Value() - before; got != 1 {
		t.Fatalf("unknown-outcome retries counted = %d, want 1", got)
	}
	if len(db.accepted) != 2 {
		t.Fatalf("committed INSERTs = %d, want the committed one and its retry", len(db.accepted))
	}
	want := record.Guardrails[0].EventID.String()
	if db.accepted[0][17] != want || db.accepted[1][17] != want {
		t.Fatalf("event ids = %v, %v; the duplicate must keep %s", db.accepted[0][17], db.accepted[1][17], want)
	}
}

func TestATransientServerAnswerIsRetriedWithoutCountingAnUnknownOutcome(t *testing.T) {
	db := &scriptedExecer{script: []error{&pgconn.PgError{Code: "40001"}}}
	before := verdictUnknownOutcome.Value()
	if err := quickStore(db).WriteBatch(context.Background(), []Record{verdictRecord(2)}); err != nil {
		t.Fatal(err)
	}
	if db.acceptedRows() != 2 || verdictUnknownOutcome.Value() != before {
		t.Fatalf("written = %d, unknown = %d", db.acceptedRows(), verdictUnknownOutcome.Value()-before)
	}
}

func TestAnOpenOutageMakesOneAttemptPerBatchWithoutWaiting(t *testing.T) {
	db := &scriptedExecer{always: &pgconn.PgError{Code: "53300"}}
	store := quickStore(db)
	var waits int
	store.sleep = func(context.Context, time.Duration) { waits++ }
	_ = store.WriteBatch(context.Background(), []Record{verdictRecord(1)})
	if waits != len(verdictRetryDelays) {
		t.Fatalf("first failure waited %d times, want %d", waits, len(verdictRetryDelays))
	}
	calls := db.calls
	_ = store.WriteBatch(context.Background(), []Record{verdictRecord(1)})
	if waits != len(verdictRetryDelays) || db.calls != calls+1 {
		t.Fatalf("during the outage: waits = %d, attempts = %d; want one attempt and no wait", waits, db.calls-calls)
	}
	// Recovery closes the outage: the next failure gets its retries again.
	db.always = nil
	_ = store.WriteBatch(context.Background(), []Record{verdictRecord(1)})
	if len(store.pendingVerdicts) != 0 || store.verdictOutage {
		t.Fatalf("held = %d, outage = %v after a successful write", len(store.pendingVerdicts), store.verdictOutage)
	}
}

func TestAnOverflowWhileTheTableIsMissingIsNotCounted(t *testing.T) {
	db := &scriptedExecer{script: []error{&pgconn.PgError{Code: "42P01"}}}
	store := quickStore(db)
	before := VerdictWriteFailures()
	_ = store.WriteBatch(context.Background(), []Record{verdictRecord(maxPendingVerdicts)})
	_ = store.WriteBatch(context.Background(), []Record{verdictRecord(5)})
	if got := VerdictWriteFailures() - before; got != 0 {
		t.Fatalf("counted %d drops on a database without the table", got)
	}
	if len(store.pendingVerdicts) != maxPendingVerdicts {
		t.Fatalf("held = %d", len(store.pendingVerdicts))
	}
}

func TestTheVerdictsOfARefusedLogBatchAreHeld(t *testing.T) {
	db := &recordingExecer{fail: map[string]error{"llm_request_logs": &pgconn.PgError{Code: "23502"}}}
	store := quickStore(db)
	if err := store.WriteBatch(context.Background(), []Record{verdictRecord(2)}); err == nil {
		t.Fatal("the refused log batch must fail")
	}
	if len(store.pendingVerdicts) != 2 {
		t.Fatalf("held = %d, want the 2 verdicts of the refused batch", len(store.pendingVerdicts))
	}
	db.fail = nil
	if err := store.WriteBatch(context.Background(), []Record{verdictRecord(1)}); err != nil {
		t.Fatal(err)
	}
	if len(store.pendingVerdicts) != 0 {
		t.Fatalf("held = %d after the next batch", len(store.pendingVerdicts))
	}
}
