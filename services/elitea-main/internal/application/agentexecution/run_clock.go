package agentexecution

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
	_ "time/tzdata" // the IANA database, whatever the image carries
	"unicode"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"google.golang.org/protobuf/proto"
)

// The date of a run (issue 4932).
//
// Every agent of a run is told one date: the person's calendar date in the
// person's time zone, or UTC. The client names its zone when it starts a chat
// turn (`time_zone`, an IANA name); a schedule or a pipeline trigger uses the
// zone it stores; every other start (a webhook, a heartbeat, an evaluation,
// an API run) has none and gets UTC. A zone this package does not know is not
// an error: the run uses UTC.
//
// The builders put the zone into the `run_clock` member of the input's
// `application` object; admission fixes the date, on its own clock, in the one
// place every start goes through. It is a member of that object and not a field
// of the input message, because a worker refuses an input with a field it does
// not know and passes over an unknown member here: a run started while workers
// of an earlier release still serve is not refused, it only has no note.
//
// A run that continues keeps the date it started with. A continuation that
// clones its run's input has it already; one that builds a fresh input takes
// it back from the stored one (restoreContinuationContext).

const (
	// runZoneUTC is the zone of a run that names none, or an unknown one.
	runZoneUTC = "UTC"
	// maxRunZoneBytes bounds the name taken from a client.
	maxRunZoneBytes = 64
)

// RunZone answers the zone a run uses for the name a client or a schedule gave:
// the name itself when it is a known IANA zone, UTC otherwise. It never
// answers "Local".
func RunZone(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > maxRunZoneBytes || strings.EqualFold(name, "local") ||
		strings.ContainsFunc(name, unicode.IsControl) {
		return runZoneUTC
	}
	if _, err := time.LoadLocation(name); err != nil {
		return runZoneUTC
	}
	return name
}

// runClockMember is the member of the input's `application` object that holds
// the run's clock. The worker reads the same name.
const runClockMember = "run_clock"

// runClock is the date of one run in the person's time zone. A builder names
// the zone only; admission adds the date.
type runClock struct {
	LocalDate string `json:"local_date,omitempty"`
	TimeZone  string `json:"time_zone"`
}

// runClockInput is the clock a builder puts into an input: the zone, and no
// date yet.
func runClockInput(zone string) runClock {
	return runClock{TimeZone: RunZone(zone)}
}

// runClockOf reads the clock of an application object; the zero value when it
// has none or an unreadable one.
func runClockOf(application map[string]json.RawMessage) runClock {
	var clock runClock
	if json.Unmarshal(application[runClockMember], &clock) != nil {
		return runClock{}
	}
	return clock
}

// FrozenRunClock answers the clock an admitted input holds, or nil when it has
// no fixed date (a run admitted before runs had one).
func FrozenRunClock(input *runtimev1.AgentExecutionInputV1) json.RawMessage {
	var application map[string]json.RawMessage
	if json.Unmarshal(input.GetApplication(), &application) != nil || runClockOf(application).LocalDate == "" {
		return nil
	}
	return bytes.Clone(application[runClockMember])
}

// withRunClock returns the application object with this clock.
func withRunClock(application map[string]json.RawMessage, clock json.RawMessage) ([]byte, error) {
	application[runClockMember] = clock
	encoded, err := json.Marshal(application)
	if err != nil {
		return nil, ErrInvalidAuthoritativeAgentInput
	}
	return encoded, nil
}

// restoreRunClock gives an input built for a continuation the clock of the run
// it continues. Without one the input is left as it is.
func restoreRunClock(input *runtimev1.AgentExecutionInputV1, clock json.RawMessage) error {
	if len(clock) == 0 {
		return nil
	}
	var application map[string]json.RawMessage
	if json.Unmarshal(input.GetApplication(), &application) != nil || application == nil {
		return ErrInvalidAuthoritativeAgentInput
	}
	encoded, err := withRunClock(application, clock)
	if err != nil {
		return err
	}
	input.Application = encoded
	return nil
}

// stampRunClock returns the input with the date of the run fixed on `now`, in
// the zone the builder named. An input that already has a date (a run that
// continues) is returned as it is.
func stampRunClock(input *runtimev1.AgentExecutionInputV1, now time.Time) (*runtimev1.AgentExecutionInputV1, error) {
	var application map[string]json.RawMessage
	if json.Unmarshal(input.GetApplication(), &application) != nil || application == nil {
		return nil, ErrInvalidAuthoritativeAgentInput
	}
	named := runClockOf(application)
	if named.LocalDate != "" {
		return input, nil
	}
	zone := RunZone(named.TimeZone)
	location, err := time.LoadLocation(zone)
	if err != nil {
		zone, location = runZoneUTC, time.UTC
	}
	clock, err := json.Marshal(runClock{LocalDate: now.In(location).Format("2006-01-02"), TimeZone: zone})
	if err != nil {
		return nil, ErrInvalidAuthoritativeAgentInput
	}
	encoded, err := withRunClock(application, clock)
	if err != nil {
		return nil, err
	}
	stamped, ok := proto.Clone(input).(*runtimev1.AgentExecutionInputV1)
	if !ok {
		return nil, ErrInvalidAuthoritativeAgentInput
	}
	stamped.Application = encoded
	return stamped, nil
}
