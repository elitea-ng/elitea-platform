package main

// The composition of the break-glass metrics (ADR-0059 R2.10b, issue 2605):
// the overdue gauge reads the break_glass section's review times. Without
// them it writes no sample, so EliteaBreakGlassReviewOverdue could never
// fire; this test keeps the composition root from dropping them.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTheBreakGlassMetricsReadTheReviewTimes(t *testing.T) {
	if newBreakGlassMetrics(nil) != nil {
		t.Fatal("metrics without a database")
	}
	// A pool to an address nothing listens on: pgxpool connects lazily, so
	// the first read fails, and it must be the review times' read that
	// fails, not "no review times".
	pool, err := pgxpool.New(t.Context(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = newBreakGlassMetrics(pool).OverdueReviews(ctx)
	if err == nil || !strings.Contains(err.Error(), "read the review times") {
		t.Fatalf("want a failed read of the review times, got %v", err)
	}
}
