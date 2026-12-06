package eliteacore

// The viewer's time zone on the two heatmap reads (ADR-0058 E10.7, issue
// 2479).
//
// For a range over 30 days a heatmap bucket is one day. Cut on the UTC grid,
// a day bucket starts at UTC midnight while the page labels it with the
// viewer's local date, so for a viewer west of UTC every event of the
// evening lands in the next day's column. With `tz` (an IANA zone name) a
// day bucket is the viewer's local day instead: the SQL truncates the
// timestamp to the day in that zone, and the Go slot grid walks local
// midnights, so empty columns line up with the counted ones and a day that
// is 23 or 25 hours long (a daylight saving change) is still one column.
// Sub-day buckets stay on the UTC grid: an hour or a 15 minute bucket is the
// same span in every whole-hour zone. Without `tz` nothing changes.
//
// The zone is validated against the IANA database Go embeds and is a bound
// parameter in the SQL, never text in it. An unknown zone is a 400.

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"
	_ "time/tzdata" // the IANA database, whatever the image carries

	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const dayBucketSeconds = 86400

// errUnknownZone reports a tz value that is not an IANA zone name.
var errUnknownZone = errors.New("tz must be an IANA time zone name, such as Europe/Berlin")

// parseHeatmapZone reads the optional tz parameter: nil when absent.
// "Local" names the server's zone, not the viewer's, and is refused.
func parseHeatmapZone(r *http.Request) (*time.Location, error) {
	raw := r.URL.Query().Get("tz")
	if raw == "" {
		return nil, nil
	}
	if raw == "Local" || len(raw) > 64 {
		return nil, errUnknownZone
	}
	loc, err := time.LoadLocation(raw)
	if err != nil {
		return nil, errUnknownZone
	}
	return loc, nil
}

// heatmapZoneOrFail is parseHeatmapZone for a handler: ok false means a 400
// was written.
func heatmapZoneOrFail(w http.ResponseWriter, r *http.Request) (*time.Location, bool) {
	loc, err := parseHeatmapZone(r)
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return nil, false
	}
	return loc, true
}

// zoned reports whether buckets of interval follow loc's days.
func zoned(loc *time.Location, interval bucketInterval) bool {
	return loc != nil && interval.seconds >= dayBucketSeconds
}

// zonedDayBucketExpression is the epoch second of the local midnight that
// starts column's day in the zone bound at placeholder zone.
func zonedDayBucketExpression(column, zone string) string {
	return fmt.Sprintf("EXTRACT(EPOCH FROM date_trunc('day', %[1]s AT TIME ZONE %[2]s) AT TIME ZONE %[2]s)::bigint", column, zone)
}

// zonedDaySlots enumerates the local midnights of loc from the day that holds
// from to the day that holds to, as epoch seconds.
func zonedDaySlots(from, to time.Time, loc *time.Location) []int64 {
	start := localMidnight(from, loc)
	end := localMidnight(to, loc)
	var slots []int64
	for day := start; !day.After(end); day = time.Date(day.Year(), day.Month(), day.Day()+1, 0, 0, 0, 0, loc) {
		slots = append(slots, day.Unix())
		if len(slots) > maxHeatmapBuckets {
			break // the caller refuses the range
		}
	}
	return slots
}

func localMidnight(t time.Time, loc *time.Location) time.Time {
	local := t.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
}

// snapToSlots moves each counted cell onto the slot that holds its bucket:
// the latest slot at or before it. Go and PostgreSQL agree on every local
// midnight that exists, but where a zone skips midnight (a daylight-saving
// change at 00:00) they can name the day's start differently, and a cell
// off the grid would vanish from the series while still in the total.
func snapToSlots(counts map[[2]int64]int64, slots []int64) map[[2]int64]int64 {
	if len(slots) == 0 {
		return counts
	}
	out := make(map[[2]int64]int64, len(counts))
	for key, n := range counts {
		i := sort.Search(len(slots), func(i int) bool { return slots[i] > key[0] }) - 1
		if i < 0 {
			i = 0
		}
		out[[2]int64{slots[i], key[1]}] += n
	}
	return out
}
