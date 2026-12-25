package securitysignal

// The store switch (main.securitySignals.enabled, ADR-0058 decisions 2 and
// 8, issue 3317) against a real migrated PostgreSQL: with it off a signal
// that is not a floor type writes no ledger row and is counted as
// rejected_store_disabled; a floor type (here the store_disabled signal the
// start-up digest raises for the switch itself) is stored and mailed to the
// security contact. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestStoreSwitchOffRefusesNonFloorAndKeepsFloorTypes(t *testing.T) {
	pool := newLedgerPool(t, 4)
	// The first start, with the switch on, records the configuration.
	boot(t, NewIngester(IngesterConfig{Keys: testKeys()}), pool, baseBoot())

	ing := NewIngester(IngesterConfig{Keys: testKeys(), ContactMail: true, StoreDisabled: true})
	in := validInput()
	if IsFloorType(in.Type) {
		t.Fatalf("%s is a floor type; the test needs one that is not", in.Type)
	}
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, err := ing.Ingest(context.Background(), tx, in)
		return err
	})
	var re *RejectError
	if !errors.As(err, &re) || re.Reason != ReasonStoreDisabled || !errors.Is(err, ErrStoreDisabled) {
		t.Fatalf("a non-floor signal with the store off: %v, want refused %s", err, ReasonStoreDisabled)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.security_signals`); n != 0 {
		t.Fatalf("%d ledger rows after a refused signal, want 0", n)
	}
	// The batch door refuses it the same way and fails nothing else.
	err = pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		results, err := ing.IngestBatch(context.Background(), tx, []Input{validInput()})
		if err != nil {
			return err
		}
		return results[0].Err
	})
	if !errors.As(err, &re) || re.Reason != ReasonStoreDisabled {
		t.Fatalf("a batched non-floor signal with the store off: %v, want refused %s", err, ReasonStoreDisabled)
	}
	dropped := scrapeSeries(t, writeText(t, ing.Metrics()))[MetricSignalsDropped]
	if got := dropped[`reason="rejected_store_disabled"`]; got != 2 {
		t.Fatalf("dropped{reason=rejected_store_disabled} = %v, want 2", got)
	}

	// The start with the switch off raises store_disabled, a floor type,
	// through the same ingester: it is recorded and mailed.
	res := boot(t, ing, pool, baseBoot().with(EnabledEnv, "false"))
	if !res.StoreDisabled {
		t.Fatalf("the store switch turned off: %+v", res)
	}
	var stored bool
	for _, s := range signalsOf(t, pool, TypeControlDisabled) {
		stored = stored || hasLabel(s, LabelChange+ChangeStoreDisabled)
	}
	if !stored {
		t.Fatal("platform.control_disabled (store_disabled) was not recorded with the store off")
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.security_signals WHERE signal_type <> $1`, TypeControlDisabled); n != 0 {
		t.Fatalf("%d ledger rows of other types, want 0", n)
	}
	mailer := &recordingContactMailer{}
	d := &ContactMailDispatcher{DB: pool, Mailer: mailer}
	if sent, failed, err := d.Dispatch(context.Background()); err != nil || sent == 0 || failed != 0 {
		t.Fatalf("Dispatch = %d sent, %d failed, %v; want the floor-type mail", sent, failed, err)
	}
	for _, m := range mailer.sent {
		if m.Type != TypeControlDisabled {
			t.Fatalf("a mail for %s with the store off", m.Type)
		}
	}
}

// storeDisabledSignals counts the platform.control_disabled signals with
// change:store_disabled.
func storeDisabledSignals(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	n := 0
	for _, s := range signalsOf(t, pool, TypeControlDisabled) {
		if hasLabel(s, LabelChange+ChangeStoreDisabled) {
			n++
		}
	}
	return n
}

// An install whose first start already has the store off still raises
// store_disabled, once: the switch-off is never silent.
func TestStoreSwitchOffAtTheFirstBootRaisesStoreDisabled(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), StoreDisabled: true})
	res := boot(t, ing, pool, baseBoot().with(EnabledEnv, "false"))
	if !res.FirstBoot || !res.StoreDisabled || res.Raised != 1 {
		t.Fatalf("first boot with the store off: %+v, want one store_disabled", res)
	}
	if n := storeDisabledSignals(t, pool); n != 1 {
		t.Fatalf("%d store_disabled signals, want 1", n)
	}
	if res := boot(t, ing, pool, baseBoot().with(EnabledEnv, "false")); res.Swapped || res.StoreDisabled || storeDisabledSignals(t, pool) != 1 {
		t.Fatalf("a second boot with the store still off raised again: %+v", res)
	}
}

// An upgrade from a release that did not apply the switch: its digest
// already holds the switch off, so nothing changed, yet the switch now drops
// signals. The first boot that applies it raises store_disabled once.
func TestStoreSwitchOffBeforeTheSwitchWasAppliedRaisesOnce(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), StoreDisabled: true})
	boot(t, ing, pool, baseBoot().with(EnabledEnv, "false"))
	// The digest as the release before the switch stored it (the ledger is
	// append-only, so the first boot's signal stays and is counted below).
	if _, err := pool.Exec(context.Background(), `
UPDATE centry.platform_config SET value = value - 'store_switch_applied' WHERE section = $1 AND key = $2`,
		BootDigestSection, BootDigestKey); err != nil {
		t.Fatal(err)
	}
	before := storeDisabledSignals(t, pool)
	res := boot(t, ing, pool, baseBoot().with(EnabledEnv, "false"))
	if !res.Swapped || !res.StoreDisabled || len(res.ControlKeys) != 0 {
		t.Fatalf("the first boot that applies the switch: %+v, want store_disabled and no changed key", res)
	}
	if n := storeDisabledSignals(t, pool); n != before+1 {
		t.Fatalf("%d store_disabled signals, want %d", n, before+1)
	}
	if res := boot(t, ing, pool, baseBoot().with(EnabledEnv, "false")); res.Swapped || storeDisabledSignals(t, pool) != before+1 {
		t.Fatalf("a later boot raised again: %+v", res)
	}
	// With the switch on, an old digest raises nothing.
	pool2 := newLedgerPool(t, 4)
	on := NewIngester(IngesterConfig{Keys: testKeys()})
	boot(t, on, pool2, baseBoot())
	if _, err := pool2.Exec(context.Background(), `
UPDATE centry.platform_config SET value = value - 'store_switch_applied' WHERE section = $1 AND key = $2`,
		BootDigestSection, BootDigestKey); err != nil {
		t.Fatal(err)
	}
	if res := boot(t, on, pool2, baseBoot()); res.Swapped || res.Raised != 0 {
		t.Fatalf("an old digest with the store on: %+v, want nothing", res)
	}
}

// A reported batch keeps its floor type when the store is off: the
// non-floor signal next to it is counted and left out, not a refusal of
// the whole batch.
func TestReportedBatchKeepsItsFloorTypeWithTheStoreOff(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), StoreDisabled: true})
	floor := validInput()
	floor.Type = TypeBreakGlassActivated
	floor.Disposition = DispositionObserved
	floor.AttributeValue = RatingDefault
	floor.ProjectID = objectids.ProjectIDFromTestNumber(uint64(0))
	floor.Actor = InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(11), Role: "subject"}
	nonFloor := validInput()
	nonFloor.ProjectID = objectids.ProjectIDFromTestNumber(uint64(0))
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		return ing.IngestReported(context.Background(), tx, []Input{nonFloor, floor})
	})
	if err != nil {
		t.Fatalf("a reported batch with the store off: %v, want the floor type stored", err)
	}
	if got := SignalTypesForTest(t, pool); len(got) != 1 || got[0] != floor.Type {
		t.Fatalf("ledger types %q, want only %s", got, floor.Type)
	}
	if got := scrapeSeries(t, writeText(t, ing.Metrics()))[MetricSignalsDropped][`reason="rejected_store_disabled"`]; got != 1 {
		t.Fatalf("dropped{reason=rejected_store_disabled} = %v, want 1", got)
	}
}
