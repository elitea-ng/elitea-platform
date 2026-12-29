package agentexecution

import (
	"strings"
	"testing"
	"time"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

// A zone this service does not know is not an error: the run uses UTC.
func TestRunZoneKeepsAKnownZoneAndAnswersUTCForAnythingElse(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"known", "America/New_York", "America/New_York"},
		{"known with spaces around", "  Asia/Tokyo ", "Asia/Tokyo"},
		{"UTC itself", "UTC", "UTC"},
		{"empty", "", "UTC"},
		{"unknown", "Mars/Olympus_Mons", "UTC"},
		{"the machine's zone", "Local", "UTC"},
		{"the machine's zone in lower case", "local", "UTC"},
		{"too long", strings.Repeat("A", 65), "UTC"},
		{"outer white space is trimmed", "\tEurope/Berlin\n", "Europe/Berlin"},
		{"control character inside", "Europe/Ber\nlin", "UTC"},
		{"not a name at all", "../../etc/passwd", "UTC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RunZone(tc.in); got != tc.want {
				t.Fatalf("RunZone(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func inputWithZone(zone string) *runtimev1.AgentExecutionInputV1 {
	return &runtimev1.AgentExecutionInputV1{RunClock: runClockInput(zone)}
}

// At 02:00 UTC on the 29th it is still the evening of the 28th in New York:
// the person asking "what is today's date" is told their own day, and a person
// on the other side of midnight is told the next one.
func TestStampRunClockIsTheDateInThePersonsZone(t *testing.T) {
	instant := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ zone, date, wantZone string }{
		{"America/New_York", "2026-12-28", "America/New_York"},
		{"UTC", "2026-12-29", "UTC"},
		{"", "2026-12-29", "UTC"},
		{"Asia/Tokyo", "2026-12-29", "Asia/Tokyo"},
		{"Pacific/Kiritimati", "2026-12-29", "Pacific/Kiritimati"},
		{"Nowhere/Land", "2026-12-29", "UTC"},
	} {
		stamped, err := stampRunClock(inputWithZone(tc.zone), instant)
		if err != nil {
			t.Fatal(err)
		}
		got := stamped.GetRunClock()
		if got.GetLocalDate() != tc.date || got.GetTimeZone() != tc.wantZone {
			t.Fatalf("zone %q: %s %s, want %s %s", tc.zone, got.GetLocalDate(), got.GetTimeZone(), tc.date, tc.wantZone)
		}
	}
	// Both sides of midnight in one zone.
	before := time.Date(2026, 12, 29, 4, 59, 59, 0, time.UTC)
	after := time.Date(2026, 12, 29, 5, 0, 0, 0, time.UTC)
	for instant, want := range map[time.Time]string{before: "2026-12-28", after: "2026-12-29"} {
		stamped, err := stampRunClock(inputWithZone("America/New_York"), instant)
		if err != nil {
			t.Fatal(err)
		}
		if got := stamped.GetRunClock().GetLocalDate(); got != want {
			t.Fatalf("%s in New York = %s, want %s", instant, got, want)
		}
	}
}

// A payload without the field (a start path that sets none) is stamped UTC.
func TestStampRunClockWithoutAClockIsUTC(t *testing.T) {
	stamped, err := stampRunClock(&runtimev1.AgentExecutionInputV1{}, time.Date(2026, 12, 28, 23, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got := stamped.GetRunClock(); got.GetLocalDate() != "2026-12-28" || got.GetTimeZone() != "UTC" {
		t.Fatalf("run clock = %v", got)
	}
}

// A run that continues keeps the date it started with: the input of a
// continuation is a clone of the first one, and nothing fixes it twice.
func TestStampRunClockKeepsTheDateOfARunThatContinues(t *testing.T) {
	first, err := stampRunClock(inputWithZone("Asia/Tokyo"), time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	again, err := stampRunClock(first, time.Date(2027, 1, 3, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if again != first || again.GetRunClock().GetLocalDate() != "2026-12-29" {
		t.Fatalf("a continuation changed the date: %v", again.GetRunClock())
	}
}

// The input the caller built is not changed: a retry of one request builds
// the same input twice.
func TestStampRunClockDoesNotChangeTheInputItWasGiven(t *testing.T) {
	input := inputWithZone("Asia/Tokyo")
	if _, err := stampRunClock(input, time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if input.GetRunClock().GetLocalDate() != "" {
		t.Fatalf("the caller's input was stamped: %v", input.GetRunClock())
	}
}
