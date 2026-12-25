package securitysignal

// IngestReported against a real PostgreSQL (ADR-0058 E2.4a, #2360): a batch
// refused for one input stores nothing and counts only the refusal, never an
// outcome for the inputs before it; an unknown project is refused with the
// reason project. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"errors"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func TestIngestReportedRefusesTheWholeBatchAndCountsNoOutcome(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	dbtest.On(pool).CreateProject(t, objectids.ProjectIDFromTestNumber(7), "seven")
	reader := sdkmetric.NewManualReader()
	ing := NewIngester(IngesterConfig{
		Keys: testKeys(), Now: steppingClock(MaxWindow + time.Second),
		Meter: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"),
	})
	good, bad := validInput(), validInput()
	bad.Actor = InputActor{Type: "user", Role: "subject"} // a person with no user id
	unknown := validInput()
	unknown.ProjectID = objectids.ProjectIDFromTestNumber(uint64(999_999))

	for _, c := range []struct {
		name   string
		batch  []Input
		reason string
	}{
		{"a refused input after a good one", []Input{good, bad}, "entry"},
		{"an unknown project", []Input{good, unknown}, ReasonProject},
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = ing.IngestReported(ctx, tx, c.batch)
		_ = tx.Rollback(ctx)
		var re *RejectError
		if !errors.As(err, &re) || re.Reason != c.reason {
			t.Fatalf("%s: %v, want a refusal %q", c.name, err, c.reason)
		}
	}
	counts := ingestCounts(t, reader)
	for key, n := range counts {
		if key != "rejected/entry" && key != "rejected/"+ReasonProject {
			t.Fatalf("a refused batch counted %s=%d", key, n)
		}
	}
	if counts["rejected/entry"] != 1 || counts["rejected/"+ReasonProject] != 1 {
		t.Fatalf("counted %v", counts)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := ing.IngestReported(ctx, tx, []Input{good}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := ingestCounts(t, reader)["ingested/"]; got != 1 {
		t.Fatalf("the good input alone counted ingested=%d", got)
	}
}
