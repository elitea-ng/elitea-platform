package agentexecution

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"google.golang.org/protobuf/proto"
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
	application, err := json.Marshal(map[string]any{
		"instructions": "Be concise", runClockMember: runClockInput(zone),
	})
	if err != nil {
		panic(err)
	}
	return &runtimev1.AgentExecutionInputV1{Application: application}
}

func inputClock(t *testing.T, input *runtimev1.AgentExecutionInputV1) runClock {
	t.Helper()
	var application map[string]json.RawMessage
	if err := json.Unmarshal(input.GetApplication(), &application); err != nil {
		t.Fatal(err)
	}
	return runClockOf(application)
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
		if got := inputClock(t, stamped); got.LocalDate != tc.date || got.TimeZone != tc.wantZone {
			t.Fatalf("zone %q: %+v, want %s %s", tc.zone, got, tc.date, tc.wantZone)
		}
		// Nothing else of the application changes.
		var application struct {
			Instructions string `json:"instructions"`
		}
		if err := json.Unmarshal(stamped.GetApplication(), &application); err != nil || application.Instructions != "Be concise" {
			t.Fatalf("application = %s, %v", stamped.GetApplication(), err)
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
		if got := inputClock(t, stamped).LocalDate; got != want {
			t.Fatalf("%s in New York = %s, want %s", instant, got, want)
		}
	}
}

// An application without a clock (a start path that sets none), or with one that
// is not readable, is stamped UTC.
func TestStampRunClockWithoutAClockIsUTC(t *testing.T) {
	for _, application := range []string{`{}`, `{"run_clock":null}`, `{"run_clock":"today"}`, `{"run_clock":{"time_zone":7}}`} {
		stamped, err := stampRunClock(
			&runtimev1.AgentExecutionInputV1{Application: []byte(application)},
			time.Date(2026, 12, 28, 23, 0, 0, 0, time.UTC),
		)
		if err != nil {
			t.Fatal(err)
		}
		if got := inputClock(t, stamped); got != (runClock{LocalDate: "2026-12-28", TimeZone: "UTC"}) {
			t.Fatalf("%s: run clock = %+v", application, got)
		}
	}
	for _, application := range []string{``, `null`, `[]`} {
		if _, err := stampRunClock(&runtimev1.AgentExecutionInputV1{Application: []byte(application)}, time.Now()); err == nil {
			t.Fatalf("an application that is no object was stamped: %q", application)
		}
	}
}

// The worker of an earlier release refuses an input with a field it does not
// know, and reads the members of the application object by name. So the clock is
// a member of that object, and the input message itself gets no new field.
func TestStampRunClockChangesOnlyTheApplicationObject(t *testing.T) {
	input := inputWithZone("Asia/Tokyo")
	stamped, err := stampRunClock(input, time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	stamped.Application = input.GetApplication()
	if !proto.Equal(stamped, input) {
		t.Fatalf("the stamp changed another field: %v", stamped)
	}
}

// A continuation whose input is a clone of the first one keeps the date:
// nothing fixes it twice.
func TestStampRunClockKeepsTheDateOfARunThatContinues(t *testing.T) {
	first, err := stampRunClock(inputWithZone("Asia/Tokyo"), time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	again, err := stampRunClock(first, time.Date(2027, 1, 3, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if again != first || inputClock(t, again).LocalDate != "2026-12-29" {
		t.Fatalf("a continuation changed the date: %+v", inputClock(t, again))
	}
}

// The input the caller built is not changed: a retry of one request builds
// the same input twice.
func TestStampRunClockDoesNotChangeTheInputItWasGiven(t *testing.T) {
	input := inputWithZone("Asia/Tokyo")
	if _, err := stampRunClock(input, time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if inputClock(t, input).LocalDate != "" {
		t.Fatalf("the caller's input was stamped: %+v", inputClock(t, input))
	}
}

// Only an input with a fixed date has a clock to restore.
func TestFrozenRunClockIsTheAdmittedOne(t *testing.T) {
	stamped, err := stampRunClock(inputWithZone("Asia/Tokyo"), time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(FrozenRunClock(stamped)); got != `{"local_date":"2026-12-29","time_zone":"Asia/Tokyo"}` {
		t.Fatalf("frozen clock = %s", got)
	}
	for _, input := range []*runtimev1.AgentExecutionInputV1{
		inputWithZone("Asia/Tokyo"), {}, {Application: []byte(`{}`)}, {Application: []byte(`null`)},
	} {
		if got := FrozenRunClock(input); got != nil {
			t.Fatalf("an input without a date has the clock %s", got)
		}
	}
}
