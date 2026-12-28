package pipelinetriggers_test

// Issue 3782: a time zone per schedule (tenant/0261) and the five-minute floor.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func (h *harness) putSchedule(t *testing.T, versionID objectids.ApplicationVersionID, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	response := h.do(t, http.MethodPut,
		fmt.Sprintf("/api/v2/pipeline_schedules/prompt_lib/%s/%s", homeProject, versionID), string(raw), nil)
	var parsed map[string]any
	_ = json.Unmarshal(response.Body.Bytes(), &parsed)
	return response.Code, parsed
}

// 0261 adds a nullable column: a row written without it reads as UTC, and the
// column refuses an empty name.
func TestScheduleTimezoneColumnIsNullableAndRefusesEmpty(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	h.saveSchedule(t, versionID, "0 9 * * *", true)

	var zone *string
	if err := h.pool.QueryRow(context.Background(),
		`SELECT timezone FROM p_00000000000000000000000000000001.pipeline_schedules WHERE version_id = $1`, versionID).Scan(&zone); err != nil {
		t.Fatalf("read timezone: %v", err)
	}
	if zone != nil {
		t.Fatalf("a schedule saved without a zone holds %q, want NULL (UTC)", *zone)
	}
	if _, err := h.pool.Exec(context.Background(),
		`UPDATE p_00000000000000000000000000000001.pipeline_schedules SET timezone = '' WHERE version_id = $1`, versionID); err == nil {
		t.Fatal("the column accepted an empty zone name")
	}
}

func TestScheduleSaveStoresReadsAndPreviewsTheZone(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)

	status, saved := h.putSchedule(t, versionID, map[string]any{
		"cron": "0 9 * * *", "active": true, "timezone": "Asia/Tokyo",
	})
	if status != http.StatusOK || saved["timezone"] != "Asia/Tokyo" {
		t.Fatalf("save = %d %v", status, saved)
	}
	next, err := time.Parse(time.RFC3339, saved["next_run"].(string))
	if err != nil {
		t.Fatalf("next_run: %v", err)
	}
	if next.UTC().Hour() != 0 || next.UTC().Minute() != 0 {
		t.Fatalf("next_run = %s, want 00:00Z (09:00 in Tokyo)", next.UTC())
	}
	if read := h.readSchedule(t, versionID); read["timezone"] != "Asia/Tokyo" {
		t.Fatalf("read = %v", read)
	}

	// A body with no `timezone` keeps the stored zone; null means UTC again.
	if status, kept := h.putSchedule(t, versionID, map[string]any{"cron": "0 10 * * *", "active": true}); status != http.StatusOK ||
		kept["timezone"] != "Asia/Tokyo" {
		t.Fatalf("a save without timezone = %d %v, want the stored zone kept", status, kept)
	}
	if status, cleared := h.putSchedule(t, versionID, map[string]any{
		"cron": "0 10 * * *", "active": true, "timezone": nil,
	}); status != http.StatusOK || cleared["timezone"] != nil {
		t.Fatalf("null timezone = %d %v, want UTC (absent)", status, cleared)
	}
}

func TestScheduleSaveRefusesAnUnknownZoneAndATooFrequentCron(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)

	for name, tc := range map[string]struct {
		body map[string]any
		code string
	}{
		"unknown zone":       {map[string]any{"cron": "0 9 * * *", "active": true, "timezone": "Mars/Olympus"}, "schedule_timezone_invalid"},
		"local zone":         {map[string]any{"cron": "0 9 * * *", "active": true, "timezone": "Local"}, "schedule_timezone_invalid"},
		"every minute":       {map[string]any{"cron": "* * * * *", "active": true}, "schedule_too_frequent"},
		"every four minutes": {map[string]any{"cron": "*/4 * * * *", "active": true, "timezone": "Europe/Berlin"}, "schedule_too_frequent"},
		"own zone prefix":    {map[string]any{"cron": "CRON_TZ=Asia/Tokyo 0 9 * * *", "active": true}, "schedule_cron_timezone_prefix"},
	} {
		status, body := h.putSchedule(t, versionID, tc.body)
		if status != http.StatusBadRequest || body["code"] != tc.code {
			t.Errorf("%s: status = %d body = %v, want 400 %s", name, status, body, tc.code)
		}
	}
	if view := h.readSchedule(t, versionID); view["configured"] == true {
		t.Fatalf("a refused save wrote a schedule: %v", view)
	}

	// A paused schedule is not held to the floor, so one saved before the
	// rule can always be stopped; starting it again is.
	if status, body := h.putSchedule(t, versionID, map[string]any{"cron": "* * * * *", "active": false}); status != http.StatusOK {
		t.Fatalf("pausing an every-minute schedule = %d %v", status, body)
	}
	// A row that carries its own zone prefix can be paused as well.
	if status, body := h.putSchedule(t, versionID, map[string]any{"cron": "CRON_TZ=Asia/Tokyo 0 9 * * *", "active": false}); status != http.StatusOK {
		t.Fatalf("pausing a CRON_TZ schedule = %d %v", status, body)
	}
	if status, body := h.putSchedule(t, versionID, map[string]any{"cron": "* * * * *", "active": true}); status != http.StatusBadRequest ||
		body["code"] != "schedule_too_frequent" {
		t.Fatalf("activating an every-minute schedule = %d %v", status, body)
	}
}

// A row saved before the floor keeps running, but never twice inside five
// minutes.
func TestAnEveryMinuteLegacyRowFiresAtMostOnceInFiveMinutes(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", true)
	if _, err := h.pool.Exec(context.Background(),
		`UPDATE p_00000000000000000000000000000001.pipeline_schedules SET cron = '* * * * *' WHERE version_id = $1`, versionID); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second)
	dispatched := 0
	for minute := range 10 {
		result, err := h.handler.RunDueSchedules(context.Background(), now.Add(time.Duration(minute)*time.Minute))
		if err != nil {
			t.Fatalf("tick %d: %v", minute, err)
		}
		dispatched += result.Dispatched
	}
	if dispatched != 2 {
		t.Fatalf("an every-minute row dispatched %d times in ten minutes, want 2 (minutes 0 and 5)", dispatched)
	}
}

// The tick evaluates the cron in the schedule's zone.
func TestTheTickFiresAtTheLocalTimeOfTheZone(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	if status, body := h.putSchedule(t, versionID, map[string]any{
		"cron": "0 9 * * *", "active": true, "timezone": "Asia/Tokyo",
	}); status != http.StatusOK {
		t.Fatalf("save = %d %v", status, body)
	}
	// Stamp a run just before 09:00 Tokyo so the next one is 09:00 JST = 00:00Z.
	if _, err := h.pool.Exec(context.Background(), `UPDATE p_00000000000000000000000000000001.pipeline_schedules
	    SET last_run = '2030-01-01 23:00:00+00' WHERE version_id = $1`, versionID); err != nil {
		t.Fatal(err)
	}
	before := h.start.count()
	if _, err := h.handler.RunDueSchedules(context.Background(), time.Date(2030, 1, 1, 23, 59, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if h.start.count() != before {
		t.Fatal("the schedule fired at 23:59Z; 09:00 in Tokyo is 00:00Z")
	}
	if _, err := h.handler.RunDueSchedules(context.Background(), time.Date(2030, 1, 2, 0, 0, 30, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if h.start.count() != before+1 {
		t.Fatal("the schedule did not fire at 09:00 in Tokyo")
	}
}
