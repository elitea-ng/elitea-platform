package securitysignal

import (
	"context"
	"testing"
)

// noBeginDB is a TxBeginner the test never calls (a call panics).
type noBeginDB struct{ TxBeginner }

// With the store switch off a reconcile round reads nothing: every gateway
// signal would be refused and counted again each round.
func TestReconcileSkipsTheRoundWhileTheStoreIsOff(t *testing.T) {
	ing := NewIngester(IngesterConfig{Keys: testKeys(), StoreDisabled: true})
	r, err := NewReconciler(ReconcileConfig{DB: noBeginDB{}, Ingester: ing})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		round, err := r.RunOnce(context.Background())
		if err != nil || round.Ran || round.Read != 0 {
			t.Fatalf("round with the store off: %+v, %v", round, err)
		}
	}
	if got := scrapeSeries(t, writeText(t, ing.Metrics()))[MetricSignalsDropped][`reason="rejected_store_disabled"`]; got != 0 {
		t.Fatalf("a skipped round counted %v refusals", got)
	}
}
