package pipelinetriggers

// Time zone and frequency rules of a pipeline schedule — issue 3782.
//
// A schedule's cron is evaluated in an IANA zone the author chose (NULL means
// UTC, which is what every row did before the column existed), and a cron whose
// fires can come closer than five minutes is refused when it is saved.
//
// # HOW A ZONE IS EVALUATED
//
// robfig/cron walks the wall clock one field at a time and steps hours with
// Add(time.Hour), which gets a daylight-saving change wrong in both directions:
// a local time the clock skips is silently dropped for that day, and one it
// repeats can match twice. So the cron is evaluated on a WALL-CLOCK axis (the
// local date and time written as if they were UTC, which has no gaps and no
// repeats) and each result is mapped back to one instant:
//
//   - an ordinary local time maps to its one instant;
//   - a REPEATED local time (clocks go back) maps to the first of its two
//     instants, and the second does not fire again, because the next search
//     starts from the wall clock of the instant that just fired;
//   - a SKIPPED local time (clocks go forward) maps to the instant the clock
//     jumps, which is the next valid instant, so the day's fire is late and not
//     lost, and several skipped times in one gap collapse into one fire.

import (
	"errors"
	"strings"
	"time"
	_ "time/tzdata" // the IANA database, whatever the image carries

	"github.com/robfig/cron/v3"
)

const (
	// minScheduleInterval is the smallest gap between two fires of one
	// schedule. It is enforced when a schedule is saved, and the tick refuses a
	// second fire inside it for a row saved before the rule existed.
	minScheduleInterval = 5 * time.Minute

	// scheduleFloorFires is how many consecutive fires the save-time check
	// measures. A daily cron is checked over almost three years, so a gap that
	// only exists across a daylight-saving change is seen.
	scheduleFloorFires = 1000

	// maxRepeatedWindowFires bounds the walk out of a repeated local hour: a
	// per-minute cron has 60 fires in one, and a window is never longer.
	maxRepeatedWindowFires = 130

	// maxScheduleTimezoneBytes bounds the stored name (the column is 64).
	maxScheduleTimezoneBytes = 64

	// utcZone is what an absent time zone means.
	utcZone = "UTC"

	// ScheduleTooFrequentCode is the `code` of the 400 a too-frequent cron
	// gets, and ScheduleTimezoneCode the one an unknown zone gets.
	ScheduleTooFrequentCode = "schedule_too_frequent"
	ScheduleTimezoneCode    = "schedule_timezone_invalid"
	// ScheduleCronZoneCode is the 400 for an expression that carries `CRON_TZ=`.
	ScheduleCronZoneCode = "schedule_cron_timezone_prefix"
)

var (
	// errScheduleTooFrequent: two fires of the cron are closer than
	// minScheduleInterval.
	errScheduleTooFrequent = errors.New("pipelinetriggers: the cron fires more often than every five minutes")
	// errScheduleTimezone: the zone is not an IANA name Go can load.
	errScheduleTimezone = errors.New("pipelinetriggers: unknown time zone")
	// errScheduleCronZonePrefix: the expression names its own zone.
	errScheduleCronZonePrefix = errors.New("pipelinetriggers: the cron expression names its own time zone")
)

// loadScheduleZone resolves a stored or requested zone name. An empty name is
// UTC. `Local` is refused: it would mean the server's zone, which differs
// between deployments.
func loadScheduleZone(name string) (*time.Location, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, utcZone) {
		return time.UTC, nil
	}
	if len(name) > maxScheduleTimezoneBytes || strings.EqualFold(name, "local") ||
		strings.ContainsAny(name, "\x00\r\n") {
		return nil, errScheduleTimezone
	}
	location, err := time.LoadLocation(name)
	if err != nil {
		return nil, errScheduleTimezone
	}
	return location, nil
}

// scheduleZoneOf is the zone a stored row is evaluated in. A name that cannot
// be loaded any more is UTC rather than a reason to stop firing: the write path
// refused it, so only a zone removed from the database later gets here.
func scheduleZoneOf(name *string) *time.Location {
	if name == nil {
		return time.UTC
	}
	location, err := loadScheduleZone(*name)
	if err != nil {
		return time.UTC
	}
	return location
}

// rejectCronZonePrefix refuses `CRON_TZ=` and `TZ=` on a new save: the zone is
// the schedule's own field, and two places to set it would disagree.
func rejectCronZonePrefix(expression string) error {
	upper := strings.ToUpper(strings.TrimSpace(expression))
	if strings.HasPrefix(upper, "CRON_TZ=") || strings.HasPrefix(upper, "TZ=") {
		return errScheduleCronZonePrefix
	}
	return nil
}

// wallClock writes an instant's local date and time in `location` as if it
// were UTC. UTC has no gaps and no repeats, so the cron can walk it safely.
func wallClock(instant time.Time, location *time.Location) time.Time {
	local := instant.In(location)
	year, month, day := local.Date()
	hour, minute, second := local.Clock()
	return time.Date(year, month, day, hour, minute, second, local.Nanosecond(), time.UTC)
}

// instantOfWall maps a wall-clock time back to an instant in `location`. See
// the file comment for the three cases.
func instantOfWall(wall time.Time, location *time.Location) time.Time {
	asUTC := time.Date(wall.Year(), wall.Month(), wall.Day(),
		wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), time.UTC)
	_, before := asUTC.Add(-24 * time.Hour).In(location).Zone()
	_, after := asUTC.Add(24 * time.Hour).In(location).Zone()
	first := asUTC.Add(-time.Duration(before) * time.Second)
	second := asUTC.Add(-time.Duration(after) * time.Second)

	firstOK := wallClock(first, location).Equal(asUTC)
	secondOK := wallClock(second, location).Equal(asUTC)
	switch {
	case firstOK && secondOK:
		// Repeated (or no change at all): the earlier instant.
		if second.Before(first) {
			return second
		}
		return first
	case firstOK:
		return first
	case secondOK:
		return second
	}

	// Skipped: the instant the clock jumps. The offset takes its new value
	// somewhere between the two candidates; find the first second that has it.
	lowSecond, highSecond := first.Unix(), second.Unix()
	if highSecond < lowSecond {
		lowSecond, highSecond = highSecond, lowSecond
	}
	for highSecond-lowSecond > 1 {
		middle := lowSecond + (highSecond-lowSecond)/2
		if _, offset := time.Unix(middle, 0).In(location).Zone(); offset == after {
			highSecond = middle
		} else {
			lowSecond = middle
		}
	}
	return time.Unix(highSecond, 0).UTC()
}

// scheduleNext is the first fire strictly after `after` of a parsed cron
// evaluated in `location`. It reports the zero time when the cron never fires
// again.
func scheduleNext(parsed cron.Schedule, location *time.Location, after time.Time) time.Time {
	if spec, ok := parsed.(*cron.SpecSchedule); ok && spec.Location != time.Local {
		// A row saved before 1.133 may carry its own `CRON_TZ=` prefix, which
		// the parser honours itself. It keeps behaving as it did.
		return parsed.Next(after)
	}
	cursor := wallClock(after, location)
	// A result can map to an instant that is not after `after` only around a
	// repeated hour, where every wall time of the window maps to its first
	// pass. Moving the cursor to that wall time walks out of the window one
	// fire at a time: at most one per minute of a window of an hour or less.
	for range maxRepeatedWindowFires {
		wall := parsed.Next(cursor)
		if wall.IsZero() {
			return time.Time{}
		}
		if instant := instantOfWall(wall, location); instant.After(after) {
			return instant
		}
		cursor = wall
	}
	return time.Time{}
}

// nextRunIn is the next fire of an expression in a zone, for the preview and
// for due-ness. It reports false for an expression the parser refuses.
func nextRunIn(expression string, location *time.Location, after time.Time) (time.Time, bool) {
	parsed, err := scheduleCronParser.Parse(expression)
	if err != nil {
		return time.Time{}, false
	}
	next := scheduleNext(parsed, location, after)
	return next, !next.IsZero()
}

// checkScheduleFloor refuses a cron whose consecutive fires, measured over
// scheduleFloorFires fires from `from`, come closer than minScheduleInterval.
//
// The gaps are measured on the wall-clock axis, where the cron is the only
// thing that makes them: a daylight-saving gap folds several skipped local
// times onto one instant, and measuring there would refuse `1 * * * *` on the
// spring-forward day for being "1 minute" after the jump, and accept it in
// July. The cron's own spacing is the same in every zone.
func checkScheduleFloor(expression string, from time.Time) error {
	parsed, err := scheduleCronParser.Parse(expression)
	if err != nil {
		return err
	}
	// The expression may carry its own zone on a row saved before 1.133;
	// the parser then reads `from` in that zone, which spaces fires alike.
	previous := parsed.Next(from.UTC())
	for range scheduleFloorFires {
		if previous.IsZero() {
			return nil
		}
		next := parsed.Next(previous)
		if next.IsZero() {
			return nil
		}
		if next.Sub(previous) < minScheduleInterval {
			return errScheduleTooFrequent
		}
		previous = next
	}
	return nil
}
