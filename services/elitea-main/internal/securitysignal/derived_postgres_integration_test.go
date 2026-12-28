package securitysignal

// Derived signal writes (issue #2355) against a real PostgreSQL. Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const fixtureDerivedType = "derived.test_fixture"

func derivedRegistry(t *testing.T) *Registry {
	t.Helper()
	r, err := buildRegistry(builtinSets, builtinDetectors)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Register(Type{
		Name: fixtureDerivedType, Title: "Fixture derived type",
		Dispositions: []Disposition{DispositionObserved},
		Severity:     []SeverityRow{{Disposition: DispositionObserved, Severity: SeverityHigh}},
		NoCoalesce:   true,
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

func writeDerived(t *testing.T, ing *Ingester, pool pgx.Tx, d Derived) (Row, Outcome, error) {
	t.Helper()
	return ing.WriteDerived(context.Background(), pool, d)
}

func TestWriteDerivedWithholdsOnlyThePersonPendingErasure(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Registry: derivedRegistry(t)})
	ctx := context.Background()
	var subject, author string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		if subject, err = SurrogateFor(ctx, tx, objectids.UserIDFromTestNumber(31)); err != nil {
			return err
		}
		author, err = SurrogateFor(ctx, tx, objectids.UserIDFromTestNumber(32))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	markErasurePending(t, pool, objectids.UserIDFromTestNumber(32))
	d := Derived{
		EventID: uuid.NewString(), Time: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), Type: fixtureDerivedType,
		ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), SubjectType: "user", Subject: subject,
		Provenance: &SignalProvenance{Kind: "attachment", Author: author},
		Count:      3, Contributing: []string{uuid.NewString()},
	}
	var (
		row Row
		out Outcome
	)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		row, out, err = writeDerived(t, ing, tx, d)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := canonicalOf(t, row)
	if c.Actor.ID != subject || c.Actor.Type != "user" {
		t.Fatalf("actor %+v: the subject is not pending erasure and must stay", c.Actor)
	}
	if c.Signal.Provenance == nil || c.Signal.Provenance.Author != "" || !out.Withheld {
		t.Fatalf("provenance %+v withheld %v: want the pending author withheld", c.Signal.Provenance, out.Withheld)
	}

	markErasurePending(t, pool, objectids.UserIDFromTestNumber(31))
	d.EventID, d.Provenance = uuid.NewString(), nil
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		row, _, err = writeDerived(t, ing, tx, d)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if c := canonicalOf(t, row); c.Actor.Type != "unknown" || c.Actor.ID != WithheldActorID {
		t.Fatalf("actor %+v: want the pending subject withheld", c.Actor)
	}
}

// TestWriteDerivedNamesAPersonTargetBySurrogateAndWithholdsItPending: the
// per-account group of #2578 names its account; a target person pending
// erasure is left out, the subject stays.
func TestWriteDerivedNamesAPersonTargetBySurrogateAndWithholdsItPending(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Registry: derivedRegistry(t)})
	ctx := context.Background()
	var subject, account string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		if subject, err = SurrogateFor(ctx, tx, objectids.UserIDFromTestNumber(41)); err != nil {
			return err
		}
		account, err = SurrogateFor(ctx, tx, objectids.UserIDFromTestNumber(42))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	d := Derived{
		EventID: uuid.NewString(), Time: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), Type: fixtureDerivedType,
		SubjectType: "user", Subject: subject, SpansProjects: true,
		Target: &Target{Type: "user", ID: account}, Count: 6, Contributing: []string{uuid.NewString()},
	}
	write := func() (Row, Outcome) {
		var (
			row Row
			out Outcome
		)
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			row, out, err = writeDerived(t, ing, tx, d)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return row, out
	}
	row, out := write()
	if c := canonicalOf(t, row); c.Target == nil || *c.Target != (Target{Type: "user", ID: account}) || out.Withheld {
		t.Fatalf("target %+v withheld %v: want the account's surrogate", c.Target, out.Withheld)
	}
	markErasurePending(t, pool, objectids.UserIDFromTestNumber(42))
	d.EventID = uuid.NewString()
	row, out = write()
	c := canonicalOf(t, row)
	if c.Target != nil || !out.Withheld || c.Actor.ID != subject {
		t.Fatalf("target %+v withheld %v actor %+v: want only the pending account withheld", c.Target, out.Withheld, c.Actor)
	}
	// A target surrogate the subjects table never issued is refused.
	d.EventID, d.Target = uuid.NewString(), &Target{Type: "user", ID: uuid.NewString()}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, _, err := writeDerived(t, ing, tx, d)
		return err
	}); err == nil {
		t.Fatal("a target surrogate the subjects table never issued was stored")
	}
}

func TestWriteDerivedRefusesATypeOutsideDerived(t *testing.T) {
	pool := newLedgerPool(t, 2)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Registry: derivedRegistry(t)})
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, _, err := writeDerived(t, ing, tx, Derived{EventID: uuid.NewString(), Time: time.Now(), Type: "access.authz_denied", Count: 1})
		return err
	})
	if !errors.Is(err, ErrNotDerived) {
		t.Fatalf("err %v, want ErrNotDerived", err)
	}
}
