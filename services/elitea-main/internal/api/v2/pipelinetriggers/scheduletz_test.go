package pipelinetriggers

import (
	"testing"
	"time"
)

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	location, err := loadScheduleZone(name)
	if err != nil {
		t.Fatalf("load %q: %v", name, err)
	}
	return location
}

func mustNext(t *testing.T, expression, zone string, after time.Time) time.Time {
	t.Helper()
	next, ok := nextRunIn(expression, mustZone(t, zone), after)
	if !ok {
		t.Fatalf("no next run for %q in %q after %s", expression, zone, after)
	}
	return next
}

func at(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestScheduleRunsInItsOwnZone(t *testing.T) {
	cases := []struct {
		name, zone, after, want string
	}{
		{"utc by default", "", "2026-01-10T00:00:00Z", "2026-01-10T09:00:00Z"},
		{"berlin in winter", "Europe/Berlin", "2026-01-10T00:00:00Z", "2026-01-10T08:00:00Z"},
		{"berlin in summer", "Europe/Berlin", "2026-07-10T00:00:00Z", "2026-07-10T07:00:00Z"},
		{"half hour zone", "Asia/Kolkata", "2026-01-10T00:00:00Z", "2026-01-10T03:30:00Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := mustNext(t, "0 9 * * *", tc.zone, at(t, tc.after))
			if !got.Equal(at(t, tc.want)) {
				t.Fatalf("next = %s, want %s", got.UTC().Format(time.RFC3339), tc.want)
			}
		})
	}
}

// A local time the clock skips fires once, at the instant the clock jumps, and
// the next day fires at the ordinary time again.
func TestScheduleSkippedLocalTimeFiresOnceAtTheJump(t *testing.T) {
	// New York, 2026-03-08: 02:00 EST jumps to 03:00 EDT at 07:00Z.
	first := mustNext(t, "30 2 * * *", "America/New_York", at(t, "2026-03-07T12:00:00Z"))
	if want := at(t, "2026-03-08T07:00:00Z"); !first.Equal(want) {
		t.Fatalf("skipped 02:30 fired at %s, want the jump at %s", first.UTC(), want)
	}
	// Stamped a few seconds late, as the tick does: not due again that day.
	second := mustNext(t, "30 2 * * *", "America/New_York", first.Add(20*time.Second))
	if want := at(t, "2026-03-09T06:30:00Z"); !second.Equal(want) {
		t.Fatalf("next after the jump = %s, want %s", second.UTC(), want)
	}
}

// Several skipped minutes collapse into one fire.
func TestScheduleSkippedHourCollapsesToOneFire(t *testing.T) {
	zone := "America/New_York"
	first := mustNext(t, "*/15 2 * * *", zone, at(t, "2026-03-07T12:00:00Z"))
	if want := at(t, "2026-03-08T07:00:00Z"); !first.Equal(want) {
		t.Fatalf("first = %s, want %s", first.UTC(), want)
	}
	second := mustNext(t, "*/15 2 * * *", zone, first)
	if want := at(t, "2026-03-09T06:00:00Z"); !second.Equal(want) {
		t.Fatalf("second = %s, want %s (the other skipped times must not fire)", second.UTC(), want)
	}
}

// A local time the clock repeats fires once, at the first of its two instants.
func TestScheduleRepeatedLocalTimeFiresOnce(t *testing.T) {
	zone := "America/New_York"
	// 2026-11-01: 02:00 EDT falls back to 01:00 EST at 06:00Z; 01:30 happens
	// at 05:30Z (EDT) and again at 06:30Z (EST).
	first := mustNext(t, "30 1 * * *", zone, at(t, "2026-10-31T12:00:00Z"))
	if want := at(t, "2026-11-01T05:30:00Z"); !first.Equal(want) {
		t.Fatalf("first = %s, want %s", first.UTC(), want)
	}
	second := mustNext(t, "30 1 * * *", zone, first.Add(15*time.Second))
	if want := at(t, "2026-11-02T06:30:00Z"); !second.Equal(want) {
		t.Fatalf("second = %s, want %s: the repeated 01:30 fired twice", second.UTC(), want)
	}
	// Asked from inside the repeated hour, after the first 01:30.
	third := mustNext(t, "30 1 * * *", zone, at(t, "2026-11-01T06:10:00Z"))
	if !third.Equal(second) {
		t.Fatalf("from the repeated hour next = %s, want %s", third.UTC(), second.UTC())
	}
}

func TestScheduleFloor(t *testing.T) {
	from := at(t, "2026-12-01T00:00:00Z")
	cases := []struct {
		cron, zone string
		refused    bool
	}{
		{"* * * * *", "", true},
		{"*/4 * * * *", "", true},
		{"0,3 * * * *", "", true},
		{"*/5 * * * *", "", false},
		{"0,5,10 * * * *", "", false},
		{"0 * * * *", "Europe/Berlin", false},
		{"30 2 * * *", "America/New_York", false},
		// Only the leap day has two close fires, far from `from`.
		{"0,2 0 29 2 *", "", true},
		{"*/5 * * * 1", "Asia/Tokyo", false},
		// Hourly at :01 is an hour apart in every zone, also across the
		// spring-forward day that folds 02:01 onto the jump.
		{"1 * * * *", "America/New_York", false},
	}
	for _, tc := range cases {
		err := checkScheduleFloor(tc.cron, from)
		if tc.refused != (err != nil) {
			t.Errorf("floor(%q, %q) = %v, refused want %v", tc.cron, tc.zone, err, tc.refused)
		}
	}
}

func TestScheduleZoneNames(t *testing.T) {
	for _, name := range []string{"Local", "local", "Mars/Olympus", "../etc/passwd", "Europe/Ber\nlin"} {
		if _, err := loadScheduleZone(name); err == nil {
			t.Errorf("zone %q was accepted", name)
		}
	}
	for _, name := range []string{"", "UTC", "utc", "Europe/Berlin", "America/Argentina/Buenos_Aires"} {
		if _, err := loadScheduleZone(name); err != nil {
			t.Errorf("zone %q refused: %v", name, err)
		}
	}
	if scheduleZoneOf(nil) != time.UTC {
		t.Error("an absent zone is not UTC")
	}
	gone := "Gone/Zone"
	if scheduleZoneOf(&gone) != time.UTC {
		t.Error("a zone that cannot be loaded must fall back to UTC")
	}
	if err := rejectCronZonePrefix("CRON_TZ=Asia/Tokyo 0 9 * * *"); err == nil {
		t.Error("a CRON_TZ prefix was accepted")
	}
	if err := rejectCronZonePrefix("0 9 * * *"); err != nil {
		t.Errorf("plain cron refused: %v", err)
	}
}

// A row saved before the floor existed keeps running, but never twice inside
// five minutes.
func TestTimeToRunNeverFiresTwiceInFiveMinutes(t *testing.T) {
	last := at(t, "2026-12-01T10:00:20Z")
	row := scheduleRow{Cron: "* * * * *", LastRun: &last}
	if timeToRun(row, at(t, "2026-12-01T10:03:00Z")) {
		t.Fatal("an every-minute row fired again after three minutes")
	}
	if timeToRun(row, at(t, "2026-12-01T10:04:59Z")) {
		t.Fatal("an every-minute row fired again before five minutes of its last minute")
	}
	if !timeToRun(row, at(t, "2026-12-01T10:05:00Z")) {
		t.Fatal("an every-minute row did not run once the gap passed")
	}
	// A five-minute cron stamped late is still on time at its next slot.
	late := at(t, "2026-12-01T10:05:50Z")
	row = scheduleRow{Cron: "*/5 * * * *", LastRun: &late}
	if !timeToRun(row, at(t, "2026-12-01T10:10:05Z")) {
		t.Fatal("a late stamp delayed the next five-minute fire")
	}
}

func TestTimeToRunUsesTheScheduleZone(t *testing.T) {
	zone := "Asia/Tokyo"
	last := at(t, "2026-12-01T00:00:00Z") // 09:00 JST
	row := scheduleRow{Cron: "0 9 * * *", Timezone: &zone, LastRun: &last}
	if timeToRun(row, at(t, "2026-12-01T23:59:00Z")) {
		t.Fatal("fired before 09:00 JST the next day")
	}
	if !timeToRun(row, at(t, "2026-12-02T00:01:00Z")) {
		t.Fatal("did not fire at 09:00 JST the next day")
	}
}

func TestScheduledPipelineInput(t *testing.T) {
	if got := scheduledPipelineInput("  "); got != "[Scheduled execution triggered]" {
		t.Fatalf("empty input = %q", got)
	}
	if got := scheduledPipelineInput("run the report"); got != "run the report" {
		t.Fatalf("own input = %q", got)
	}
}

// In the second pass of a repeated hour a frequent cron still finds its next
// fire: the walk out of the window is not cut short.
func TestScheduleNextFromTheSecondPassOfARepeatedHour(t *testing.T) {
	// Berlin, 2026-10-25: 03:00 CEST falls back to 02:00 CET at 01:00Z, so
	// 02:xx happens at 00:xxZ (first) and 01:xxZ (second).
	after := at(t, "2026-10-25T01:10:00Z")
	got := mustNext(t, "*/5 * * * *", "Europe/Berlin", after)
	if want := at(t, "2026-10-25T02:00:00Z"); !got.Equal(want) {
		t.Fatalf("next = %s, want %s (03:00 CET, after the repeated hour)", got.UTC(), want)
	}
}
