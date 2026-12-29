package notify_test

// One notification for an open break (securitysignal.NotifyOnce): the summary
// row of a closed window is not notified, a break that goes on is notified once
// and then once a day, two breaks at one time are two notifications, and a
// break that comes back after a window without it, or that differs in its
// position, is notified at once. Another type is not touched. Skipped without
// ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// breakKey is the dedup key of one break (a keyed digest: a letter repeated).
func breakKey(letter string) string { return "k1:" + strings.Repeat(letter, 64) }

// appendLedgerRow appends a platform signal recorded at at. A count above 0
// makes it the summary row of a window.
func appendLedgerRow(t *testing.T, pool *pgxpool.Pool, typ, key string, count int64, at time.Time) string {
	t.Helper()
	ctx := context.Background()
	eventID := uuid.NewString()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := securitysignal.NewAppenderWithClock(nil, func() time.Time { return at }).Append(ctx, tx, securitysignal.Entry{
			EventID: eventID, Time: at, Actor: securitysignal.Actor{Type: "system", ID: "elitea-main"},
			Signal: securitysignal.Signal{
				Type: typ, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "platform", Severity: "critical",
				Origin: securitysignal.OriginServer, DedupKey: key, Count: count,
			},
		})
		return err
	})
	if err != nil {
		t.Fatalf("append %s: %v", typ, err)
	}
	return eventID
}

func notifiedUsers(t *testing.T, pool *pgxpool.Pool, eventID string) []objectids.UserID {
	t.Helper()
	return recipientsOf(bellRows(t, pool, `meta->>'signal_id' = $1`, eventID))
}

func notifiedTo(t *testing.T, pool *pgxpool.Pool, eventID string, user objectids.UserID) int {
	t.Helper()
	return len(bellRows(t, pool, `meta->>'signal_id' = $1 AND user_id = $2`, eventID, user))
}

func TestAnOpenBreakNotifiesOnceThenOnceADayAndItsSummariesNeverDo(t *testing.T) {
	pool := newCorpusPool(t)
	auditor := createUser(t, pool, "once-auditor@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(14*time.Minute + 45*time.Second)

	// A break of 27 hours: one row when each hour's window opens, one summary
	// when it closes.
	var firsts, summaries []string
	for hour := range 27 {
		at := start.Add(time.Duration(hour) * time.Hour)
		firsts = append(firsts, appendLedgerRow(t, pool, securitysignal.TypeChainBroken, breakKey("a"), 0, at))
		summaries = append(summaries, appendLedgerRow(t, pool, securitysignal.TypeChainBroken, breakKey("a"), 4, at.Add(45*time.Minute)))
	}
	runOnce(t, newDispatcher(t, pool, 0))
	runOnce(t, newDispatcher(t, pool, 0)) // the overlap reads rows again: nothing changes

	for hour, id := range firsts {
		want := 0
		if hour == 0 || hour == 24 {
			want = 1 // the first, and the reminder a day later
		}
		if got := notifiedTo(t, pool, id, auditor); got != want {
			t.Errorf("hour %d: %d notifications, want %d", hour, got, want)
		}
	}
	for hour, id := range summaries {
		if users := notifiedUsers(t, pool, id); len(users) != 0 {
			t.Errorf("the summary of hour %d was notified to %v", hour, users)
		}
	}
	// The ledger is as it was: every row is there.
	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signals WHERE signal_type = 'platform.chain_broken'`); n != 54 {
		t.Fatalf("%d ledger rows, want 54", n)
	}
}

func TestTwoBreaksAtOneTimeAreTwoNotificationsAndABreakThatChangesIsNewsAtOnce(t *testing.T) {
	pool := newCorpusPool(t)
	auditor := createUser(t, pool, "once-two@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(10 * time.Minute)
	at := func(hour int, minute int) time.Time {
		return start.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
	}
	typ := securitysignal.TypeChainBroken
	a0 := appendLedgerRow(t, pool, typ, breakKey("a"), 0, at(0, 0))
	b0 := appendLedgerRow(t, pool, typ, breakKey("b"), 0, at(0, 1))
	a1 := appendLedgerRow(t, pool, typ, breakKey("a"), 0, at(1, 0))
	b1 := appendLedgerRow(t, pool, typ, breakKey("b"), 0, at(1, 1))
	// The break a changes (another sequence: another dedup key) in hour 2.
	a2 := appendLedgerRow(t, pool, typ, breakKey("c"), 0, at(2, 0))
	b2 := appendLedgerRow(t, pool, typ, breakKey("b"), 0, at(2, 1))
	runOnce(t, newDispatcher(t, pool, 0))
	for name, want := range map[string]struct {
		id string
		n  int
	}{"a0": {a0, 1}, "b0": {b0, 1}, "a1": {a1, 0}, "b1": {b1, 0}, "a changed": {a2, 1}, "b2": {b2, 0}} {
		if got := notifiedTo(t, pool, want.id, auditor); got != want.n {
			t.Errorf("%s: %d notifications, want %d", name, got, want.n)
		}
	}
}

func TestABreakThatComesBackAfterAGoodWindowIsNewsAtOnce(t *testing.T) {
	pool := newCorpusPool(t)
	auditor := createUser(t, pool, "once-back@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(10 * time.Minute)
	typ := securitysignal.TypeChainBroken
	first := appendLedgerRow(t, pool, typ, breakKey("a"), 0, start)
	goes := appendLedgerRow(t, pool, typ, breakKey("a"), 0, start.Add(time.Hour))
	// No row for two windows: the chain verified. Then the same break again.
	back := appendLedgerRow(t, pool, typ, breakKey("a"), 0, start.Add(4*time.Hour))
	again := appendLedgerRow(t, pool, typ, breakKey("a"), 0, start.Add(5*time.Hour))
	runOnce(t, newDispatcher(t, pool, 0))
	for name, want := range map[string]struct {
		id string
		n  int
	}{"first": {first, 1}, "goes on": {goes, 0}, "back": {back, 1}, "again": {again, 0}} {
		if got := notifiedTo(t, pool, want.id, auditor); got != want.n {
			t.Errorf("%s: %d notifications, want %d", name, got, want.n)
		}
	}
}

// Another type keeps every rule it had: its repeats and its summaries are
// notified.
func TestOtherTypesAreNotHeldBack(t *testing.T) {
	pool := newCorpusPool(t)
	auditor := createUser(t, pool, "once-other@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour).Add(10 * time.Minute)
	typ := "platform.control_disabled"
	rows := []string{
		appendLedgerRow(t, pool, typ, breakKey("a"), 0, start),
		appendLedgerRow(t, pool, typ, breakKey("a"), 0, start.Add(time.Hour)),
		appendLedgerRow(t, pool, typ, breakKey("a"), 3, start.Add(2*time.Hour)),
	}
	runOnce(t, newDispatcher(t, pool, 0))
	for i, id := range rows {
		if got := notifiedTo(t, pool, id, auditor); got != 1 {
			t.Errorf("row %d: %d notifications, want 1", i, got)
		}
	}
}
