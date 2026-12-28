package rules_test

// The rule derived.admin_membership_spread of ADR-0059 R1.11 (#2578) as
// registered on Default, against PostgreSQL with the test clock: real
// ingest, real counters, the membership signal naming its recipient by
// surrogate. No test sleeps.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

const spreadType = securitysignal.TypeAdminMembershipSpread

// Distinctive user ids, so a clear id is recognisable in any stored text.
var (
	actorB = objectids.UserIDFromTestNumber(918273642)
)

var actorA = objectids.UserIDFromTestNumber(918273641)

var account1 = objectids.UserIDFromTestNumber(827364551)

// accountN is a distinct receiving account per n.
func accountN(n int) objectids.UserID { return objectids.UserIDFromTestNumber(uint64(827364600 + n)) }

// spreadReplica is one replica over Default (the registered rule).
func spreadReplica(t *testing.T, c *clock) replica {
	t.Helper()
	return newReplica(t, rules.Default(), c, nil)
}

// grantIn is a membership by actor of account in project at the clock time.
func grantIn(c *clock, actor objectids.UserID, project int64, account objectids.UserID) securitysignal.Input {
	in := grant(actor, project, account)
	in.Time = c.Now()
	return in
}

func TestSixGrantsByOneActorInOneDayGiveOneDerivedSignalAndFiveGiveNone(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := spreadReplica(t, c)
	var events []string
	for p := 1; p <= 5; p++ {
		c.Set(nine.Add(time.Duration(p) * time.Hour))
		in := grantIn(c, actorA, int64(100+p), accountN(p))
		events = append(events, in.EventID)
		ingest(t, pool, r, in)
	}
	if n := len(derivedSignals(t, pool, spreadType)); n != 0 {
		t.Fatalf("five grants fired %d derived signals, want none", n)
	}
	c.Set(nine.Add(7 * time.Hour))
	in := grantIn(c, actorA, 106, accountN(6))
	events = append(events, in.EventID)
	ingest(t, pool, r, in)
	got := derivedSignals(t, pool, spreadType)
	if len(got) != 1 {
		t.Fatalf("%d derived signals after six grants, want 1", len(got))
	}
	sig := got[0].Canonical
	if sig.Signal.Count != 6 || len(sig.Signal.Folded) != 6 {
		t.Fatalf("count %d folded %v, want six contributing signals", sig.Signal.Count, sig.Signal.Folded)
	}
	for _, id := range events {
		if !slices.Contains(sig.Signal.Folded, id) {
			t.Fatalf("the derived signal does not list contributing signal %s: %v", id, sig.Signal.Folded)
		}
	}
	if sig.Actor.ID != surrogateOf(t, pool, actorA) || sig.Actor.Role != "subject" {
		t.Fatalf("derived actor %+v, want actor A's surrogate", sig.Actor)
	}
	if sig.Signal.Severity != securitysignal.SeverityHigh || !got[0].ProjectID.IsZero() {
		t.Fatalf("severity %s project %s, want high in the platform partition", sig.Signal.Severity, got[0].ProjectID)
	}
	// Six accounts: the per-actor group fired, so no account is named.
	if sig.Target != nil || !slices.Contains(sig.Signal.Labels, "group:subject") {
		t.Fatalf("target %+v labels %v, want the per-actor group", sig.Target, sig.Signal.Labels)
	}
	// One derived signal per actor per window: more projects later the same
	// day add none.
	for p := 7; p <= 12; p++ {
		c.Set(nine.Add(8*time.Hour + time.Duration(p)*time.Minute))
		ingest(t, pool, r, grantIn(c, actorA, int64(100+p), accountN(p)))
	}
	if n := len(derivedSignals(t, pool, spreadType)); n != 1 {
		t.Fatalf("%d derived signals in one window, want 1", n)
	}
}

func TestGrantsByTwoActorsAreNotAddedTogether(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := spreadReplica(t, c)
	// Five projects each, four of them the same, and the same account:
	// together they span six projects, but neither actor reaches six.
	for p := 1; p <= 5; p++ {
		c.Set(nine.Add(time.Duration(p) * time.Minute))
		ingest(t, pool, r, grantIn(c, actorA, int64(100+p), account1))
		if p < 5 {
			ingest(t, pool, r, grantIn(c, actorB, int64(100+p), account1))
		}
	}
	ingest(t, pool, r, grantIn(c, actorB, 200, account1))
	if n := len(derivedSignals(t, pool, spreadType)); n != 0 {
		t.Fatalf("grants by two actors fired %d derived signals, want none", n)
	}
	// One more for actor A (its sixth project) fires actor A only.
	ingest(t, pool, r, grantIn(c, actorA, 202, accountN(3)))
	got := derivedSignals(t, pool, spreadType)
	if len(got) != 1 || got[0].Canonical.Actor.ID != surrogateOf(t, pool, actorA) {
		t.Fatalf("derived %+v, want one signal for actor A", got)
	}
}

func TestSixGrantsToOneAccountRaiseTheSignalThroughThePerAccountCounter(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := spreadReplica(t, c)
	for p := 1; p <= 6; p++ {
		c.Set(nine.Add(time.Duration(p) * time.Minute))
		ingest(t, pool, r, grantIn(c, actorA, int64(100+p), account1))
	}
	got := derivedSignals(t, pool, spreadType)
	if len(got) != 1 {
		t.Fatalf("%d derived signals, want 1", len(got))
	}
	sig := got[0].Canonical
	account := surrogateOf(t, pool, account1)
	if sig.Target == nil || *sig.Target != (securitysignal.Target{Type: "user", ID: account}) {
		t.Fatalf("derived target %+v, want the account's surrogate", sig.Target)
	}
	if !slices.Contains(sig.Signal.Labels, "group:subject+target") || sig.Signal.Count != 6 {
		t.Fatalf("labels %v count %d, want the per-account group with six projects", sig.Signal.Labels, sig.Signal.Count)
	}
	if sig.Actor.ID != surrogateOf(t, pool, actorA) {
		t.Fatalf("derived actor %+v, want actor A", sig.Actor)
	}
}

// TestARedeliveredOrRepeatedGrantDoesNotDoubleCount: the member is the
// project, so a redelivered signal and a second membership in the same
// project are one member.
func TestARedeliveredOrRepeatedGrantDoesNotDoubleCount(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := spreadReplica(t, c)
	for p := 1; p <= 5; p++ {
		in := grantIn(c, actorA, int64(100+p), accountN(p))
		ingest(t, pool, r, in)
		if out := ingest(t, pool, r, in); !out.Duplicate {
			t.Fatalf("redelivery of %s was not a duplicate: %+v", in.EventID, out)
		}
		ingest(t, pool, r, grantIn(c, actorA, int64(100+p), accountN(p+10)))
	}
	if n := len(derivedSignals(t, pool, spreadType)); n != 0 {
		t.Fatalf("fifteen signals in five projects fired %d, want none", n)
	}
}

func TestTwoReplicasCountOneActorOnceAndWriteOneDerivedSignal(t *testing.T) {
	pool := newPool(t, 8)
	c := newClock(nine)
	replicas := []replica{spreadReplica(t, c), spreadReplica(t, c)}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			r := replicas[g%2]
			for p := 0; p < 3; p++ {
				in := grantIn(c, actorA, int64(100+(g*3+p)%9), accountN(g))
				if err := ingestErr(pool, r, in); err != nil {
					t.Errorf("ingest: %v", err)
				}
			}
		}(g)
	}
	wg.Wait()
	if n := len(derivedSignals(t, pool, spreadType)); n != 1 {
		t.Fatalf("%d derived signals from two replicas, want 1", n)
	}
}

// TestAPendingRecipientIsWithheldAndTheActorStillCounts: policy A. A
// recipient pending erasure is left out of the target, the signal is stored
// and the per-actor count still counts it.
func TestAPendingRecipientIsWithheldAndTheActorStillCounts(t *testing.T) {
	pool := newPool(t, 4)
	ctx := context.Background()
	c := newClock(nine)
	r := spreadReplica(t, c)
	surrogateOf(t, pool, account1)
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, account1); err != nil {
		t.Fatal(err)
	}
	var first string
	for p := 1; p <= 6; p++ {
		in := grantIn(c, actorA, int64(100+p), account1)
		if p == 1 {
			first = in.EventID
		}
		if out := ingest(t, pool, r, in); !out.Withheld {
			t.Fatalf("grant %d: outcome %+v, want the recipient withheld", p, out)
		}
	}
	if stored := storedSignal(t, pool, first); stored.Target != nil {
		t.Fatalf("stored target %+v, want the pending recipient left out", stored.Target)
	}
	got := derivedSignals(t, pool, spreadType)
	if len(got) != 1 || got[0].Canonical.Target != nil || got[0].Canonical.Actor.ID != surrogateOf(t, pool, actorA) {
		t.Fatalf("derived %+v, want one signal for actor A naming no account", got)
	}
}

// TestTheRecipientIsNeverStoredOrLoggedInClear: the stored signal names the
// recipient by its surrogate; no user id appears in the ledger row, the
// counters, the fires or the logs.
func TestTheRecipientIsNeverStoredOrLoggedInClear(t *testing.T) {
	pool := newPool(t, 4)
	ctx := context.Background()
	c := newClock(nine)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	reg := fixtureRegistry(t)
	ev, err := rules.New(rules.Config{Rules: rules.Default(), Registry: reg, Now: c.Now, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	r := replica{ing: securitysignal.NewIngester(securitysignal.IngesterConfig{
		Keys: signaltest.Keys(), Registry: reg, Now: c.Now, Counters: ev, Logger: logger,
	}), ev: ev}
	var first string
	for p := 1; p <= 6; p++ {
		in := grantIn(c, actorA, int64(100+p), account1)
		if p == 1 {
			first = in.EventID
		}
		ingest(t, pool, r, in)
	}
	if n := len(derivedSignals(t, pool, spreadType)); n != 1 {
		t.Fatalf("%d derived signals, want 1", n)
	}
	stored := storedSignal(t, pool, first)
	if stored.Target == nil || *stored.Target != (securitysignal.Target{Type: "user", ID: surrogateOf(t, pool, account1)}) {
		t.Fatalf("stored target %+v, want the recipient's surrogate", stored.Target)
	}
	clearIDs := []string{account1.String(), actorA.String()}
	for _, table := range []string{"security_signals", "security_signal_counters", "security_signal_rule_fires"} {
		rows, err := pool.Query(ctx, `SELECT row_to_json(t)::text FROM elitea_runtime.`+table+` t`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var text string
			if err := rows.Scan(&text); err != nil {
				t.Fatal(err)
			}
			for _, id := range clearIDs {
				if strings.Contains(text, id) {
					t.Fatalf("%s holds the user id %s in clear: %s", table, id, text)
				}
			}
		}
		rows.Close()
	}
	for _, id := range clearIDs {
		if strings.Contains(logs.String(), id) {
			t.Fatalf("the logs hold the user id %s: %s", id, logs.String())
		}
	}
}

func ingestErr(pool *pgxpool.Pool, r replica, in securitysignal.Input) error {
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, _, err := r.ing.IngestWithOutcome(ctx, tx, in); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// storedSignal is the chained form of one stored signal.
func storedSignal(t *testing.T, pool *pgxpool.Pool, eventID string) securitysignal.Canonical {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(context.Background(),
		`SELECT canonical FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, uuid.MustParse(eventID).String()).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var c securitysignal.Canonical
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}
