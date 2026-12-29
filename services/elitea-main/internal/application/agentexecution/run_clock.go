package agentexecution

import (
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
// The builders put the zone into `AgentExecutionInputV1.run_clock`; admission
// fixes the date, on its own clock, in the one place every start goes through.
// A continuation clones its run's input, so it keeps the date: nothing here
// runs twice for one run.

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

// runClockInput is the clock a builder puts into an input: the zone, and no
// date yet.
func runClockInput(zone string) *runtimev1.RunClockV1 {
	return &runtimev1.RunClockV1{TimeZone: RunZone(zone)}
}

// stampRunClock returns the input with the date of the run fixed on `now`, in
// the zone the builder named. An input that already has a date (a run that
// continues) is returned as it is.
func stampRunClock(input *runtimev1.AgentExecutionInputV1, now time.Time) (*runtimev1.AgentExecutionInputV1, error) {
	if input.GetRunClock().GetLocalDate() != "" {
		return input, nil
	}
	zone := RunZone(input.GetRunClock().GetTimeZone())
	location, err := time.LoadLocation(zone)
	if err != nil {
		zone, location = runZoneUTC, time.UTC
	}
	stamped, ok := proto.Clone(input).(*runtimev1.AgentExecutionInputV1)
	if !ok {
		return nil, ErrInvalidAuthoritativeAgentInput
	}
	stamped.RunClock = &runtimev1.RunClockV1{
		LocalDate: now.In(location).Format("2006-01-02"),
		TimeZone:  zone,
	}
	return stamped, nil
}
