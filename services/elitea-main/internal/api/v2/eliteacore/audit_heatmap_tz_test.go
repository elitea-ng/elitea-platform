package eliteacore

// The heatmap time zone (ADR-0058 E10.7, issue 2479) without a database: the
// handler has no pool, so the slot grid it answers is the grid alone.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

type tzHeatmapBody struct {
	Data []struct {
		Data []struct {
			X int64 `json:"x"`
		} `json:"data"`
	} `json:"data"`
	Metadata struct {
		IntervalSeconds int64 `json:"interval_seconds"`
	} `json:"metadata"`
}

func heatmapRouter() chi.Router {
	handler := NewHandler(nil)
	router := chi.NewRouter()
	router.Get("/elitea_core/audit_heatmap/{mode}", handler.AuditHeatmap)
	router.Get("/elitea_core/audit_trace_heatmap/{mode}", handler.AuditTraceHeatmap)
	return router
}

func heatmapSlots(t *testing.T, router chi.Router, target string) []int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s: status %d %s", target, recorder.Code, recorder.Body.String())
	}
	var body tzHeatmapBody
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Metadata.IntervalSeconds != dayBucketSeconds {
		t.Fatalf("interval %d, want a day", body.Metadata.IntervalSeconds)
	}
	slots := make([]int64, 0, len(body.Data[0].Data))
	for _, p := range body.Data[0].Data {
		slots = append(slots, p.X)
	}
	return slots
}

// A 31-day window over a daylight saving change: with tz every slot is a
// local midnight in New York, one per local day; without tz the grid is UTC
// midnights, as before.
func TestHeatmapSlotsFollowTheViewersDays(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	const window = "date_from=2026-10-20T12:00:00Z&date_to=2026-11-20T12:00:00Z"
	router := heatmapRouter()
	for _, path := range []string{"audit_heatmap", "audit_trace_heatmap"} {
		zoned := heatmapSlots(t, router, "/elitea_core/"+path+"/administration?"+window+"&tz=America/New_York")
		if len(zoned) != 32 {
			t.Fatalf("%s: %d local days, want 32", path, len(zoned))
		}
		for i, slot := range zoned {
			local := time.Unix(slot, 0).In(ny)
			if local.Hour() != 0 || local.Minute() != 0 || local.Second() != 0 {
				t.Fatalf("%s: slot %d is %s, not a local midnight", path, i, local)
			}
			if i > 0 && time.Unix(zoned[i-1], 0).In(ny).AddDate(0, 0, 1).Unix() != slot {
				t.Fatalf("%s: slot %d does not follow the day before (across the DST change)", path, i)
			}
		}
		utc := heatmapSlots(t, router, "/elitea_core/"+path+"/administration?"+window)
		for i, slot := range utc {
			if slot%dayBucketSeconds != 0 {
				t.Fatalf("%s: without tz slot %d is %d, off the UTC day grid", path, i, slot)
			}
		}
	}
}

func TestHeatmapRefusesAnUnknownZone(t *testing.T) {
	router := heatmapRouter()
	const window = "date_from=2026-10-20T12:00:00Z&date_to=2026-11-20T12:00:00Z"
	for _, tz := range []string{"Mars/Olympus", "Local", "..%2Fetc%2Fpasswd", "America/New_York%27%3B", "+05:00"} {
		for _, path := range []string{"audit_heatmap", "audit_trace_heatmap"} {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/elitea_core/"+path+"/administration?"+window+"&tz="+tz, nil))
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("%s tz=%s: status %d, want 400", path, tz, recorder.Code)
			}
		}
	}
}

// Sub-day buckets stay on the UTC grid with tz.
func TestHeatmapSubDayBucketsIgnoreTheZone(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Kolkata")
	if zoned(loc, bucketInterval{seconds: 3600}) || !zoned(loc, defaultHeatmapInterval) || zoned(nil, defaultHeatmapInterval) {
		t.Fatal("zoned() does not apply to day buckets only")
	}
}

// A counted bucket that is not exactly on the grid (a zone whose
// daylight-saving change skips midnight, where Go and PostgreSQL can name
// the day's start an hour apart) lands on the slot that holds it, so the
// series still sums to the total.
func TestHeatmapCountsOffTheGridSnapToTheirSlot(t *testing.T) {
	slots := []int64{1000, 87400, 173800}
	counts := map[[2]int64]int64{
		{87400 + 3600, 2}: 3, // an hour after its slot's midnight
		{87400, 2}:        1,
		{1000, 0}:         2,
		{500, 1}:          4, // before the first slot: the first slot
	}
	got := snapToSlots(counts, slots)
	want := map[[2]int64]int64{{87400, 2}: 4, {1000, 0}: 2, {1000, 1}: 4}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
