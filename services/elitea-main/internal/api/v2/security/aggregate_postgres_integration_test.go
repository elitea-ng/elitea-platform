package security_test

// The aggregates against PostgreSQL (ADR-0058 E5.2b, issue 2668): an epoch
// link row (a chain record the appender writes when a partition rotates)
// is never counted. Skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func appendPlatformSignalAt(t *testing.T, pool *pgxpool.Pool, clock time.Time) securitysignal.Row {
	t.Helper()
	ctx := context.Background()
	var row securitysignal.Row
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		row, err = securitysignal.NewAppenderWithClock(nil, func() time.Time { return clock }).Append(ctx, tx, securitysignal.Entry{
			EventID: uuid.NewString(), Time: time.Now(), Actor: securitysignal.Actor{Type: "system", ID: "elitea-main"},
			Signal: securitysignal.Signal{
				Type: "platform.control_disabled", TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "platform",
				Severity: securitysignal.SeverityHigh, Origin: securitysignal.OriginServer,
			},
		})
		return err
	})
	if err != nil {
		t.Fatalf("append a platform signal: %v", err)
	}
	return row
}

func TestTheAggregatesNeverCountAnEpochLink(t *testing.T) {
	pool := newCorpusPool(t)
	first := appendPlatformSignalAt(t, pool, time.Now())
	// At the platform partition's boundary (the rotation clock) the appender
	// writes the epoch link, timed at the boundary, before the signal.
	boundary := securitysignal.EpochBoundary(securitysignal.PlatformPartition, first.RecordedAt)
	second := appendPlatformSignalAt(t, pool, boundary)
	if second.Epoch != first.Epoch+1 {
		t.Fatalf("the partition did not rotate: epochs %d and %d", first.Epoch, second.Epoch)
	}
	var links int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.security_signals WHERE signal_type = 'chain.epoch_link'`).Scan(&links); err != nil || links != 1 {
		t.Fatalf("%d epoch links (%v), want 1", links, err)
	}

	h := security.NewHandler(security.NewPostgresStore(pool))
	r := chi.NewRouter()
	r.Get("/admin"+security.AdminAggregatePath, h.AdminAggregate)
	since := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	// The range covers both the signals and the link's time.
	until := boundary.Add(time.Hour).UTC().Format(time.RFC3339)
	rec := serve(t, r, "/admin/security_signals/aggregates?since="+since+"&until="+until+"&bucket=1d")
	if rec.Code != http.StatusOK {
		t.Fatalf("aggregates: %d %s", rec.Code, rec.Body.String())
	}
	got := decode[security.Aggregates](t, rec)
	var series int64
	for _, p := range got.Series {
		if p.Category != "platform" {
			t.Fatalf("a series point of category %q: %+v", p.Category, p)
		}
		series += p.Count
	}
	if series != 2 || got.OpenHighSeverity != 2 {
		t.Fatalf("series %d, open high %d: want the 2 signals and not the link", series, got.OpenHighSeverity)
	}
	if len(got.TopProjects) != 1 || got.TopProjects[0].ProjectID != objectids.ProjectIDFromTestNumber(uint64(0)) || got.TopProjects[0].Count != 2 {
		t.Fatalf("top projects %+v, want the platform partition with 2", got.TopProjects)
	}
}
