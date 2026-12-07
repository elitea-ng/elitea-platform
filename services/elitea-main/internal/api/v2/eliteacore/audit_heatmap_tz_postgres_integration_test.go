package eliteacore_test

// The heatmap time zone against PostgreSQL (ADR-0058 E10.7, issue 2479): with
// tz a day bucket is the viewer's local day, counted by the SQL on the same
// local midnights the slot grid lists; without tz the buckets are UTC days.

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

func TestAuditHeatmapDayBucketsFollowTheViewersZone(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// 22:30 on 2 March in New York is 03:30 UTC on 3 March: a UTC grid puts
	// it in the 3 March column, the viewer's day is 2 March.
	evening := time.Date(2026, 3, 2, 22, 30, 0, 0, ny)
	seedAuditEvents(t, pool, []seedSpan{{offset: evening.Sub(baseInstant), eventType: "api", action: "late", projectID: 1, durationMS: 5}})
	from, to := time.Date(2026, 2, 10, 12, 0, 0, 0, time.UTC), time.Date(2026, 3, 13, 12, 0, 0, 0, time.UTC)

	for _, path := range []string{"audit_heatmap", "audit_trace_heatmap"} {
		zoned := decodeOK[heatmapBody](t, auditGet(t, router, heatmapURL(path, from, to, "tz=America/New_York")), path)
		if zoned.Metadata.IntervalSeconds != 86400 {
			t.Fatalf("%s: interval %d, want a day", path, zoned.Metadata.IntervalSeconds)
		}
		localDay := time.Date(2026, 3, 2, 0, 0, 0, 0, ny).Unix()
		assertOnlyBucket(t, path+" with tz", seriesByID(t, zoned, "<10ms"), localDay)
		for _, p := range zoned.Data[0].Data {
			if local := time.Unix(p.X, 0).In(ny); local.Hour() != 0 || local.Minute() != 0 {
				t.Fatalf("%s: slot %s is not a local midnight", path, local)
			}
		}

		plain := decodeOK[heatmapBody](t, auditGet(t, router, heatmapURL(path, from, to, "")), path)
		utcDay := time.Date(2026, 3, 3, 0, 0, 0, 0, time.UTC).Unix()
		assertOnlyBucket(t, path+" without tz", seriesByID(t, plain, "<10ms"), utcDay)
	}
}

// assertOnlyBucket checks that the one counted cell of series is at slot,
// and that slot is on the grid.
func assertOnlyBucket(t *testing.T, what string, series heatmapSeries, slot int64) {
	t.Helper()
	found := false
	for _, p := range series.Data {
		switch {
		case p.X == slot:
			found = true
			if p.Y == nil || *p.Y != 1 {
				t.Fatalf("%s: the bucket at %d holds %v, want 1", what, slot, p.Y)
			}
		case p.Y != nil:
			t.Fatalf("%s: an event counted at %d, want only %d", what, p.X, slot)
		}
	}
	if !found {
		t.Fatalf("%s: slot %d is not on the grid", what, slot)
	}
}
