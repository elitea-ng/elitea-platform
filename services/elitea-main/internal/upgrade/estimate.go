package upgrade

import (
	"fmt"
	"sort"
	"time"
)

// The speeds of the copy of objects and of the stamp of vectors are a plan and
// not a measurement. The per-project times of the migrations and of the
// conversion are measured, on a real upgrade of an installation of about 1,055
// projects, 2,100 users, 452 tables and 2.1 million rows: the migrations of the
// copy took 43 min 35 s (2.5 s a project), the conversion 38 min 8 s (2.2 s a
// project), the wait for open runs the whole 10 minutes, and the verify 2 min
// 44 s; 1 h 47 min in all. An estimate that counted bytes alone said 18
// minutes, because the time of these two steps follows the number of projects
// (each has its own schema to migrate and convert) and not the size of the
// data. So the estimate is a range: the low figure takes the measured rates and
// no wait for runs, and the high figure takes them one and a half times slower
// and waits the whole time for open runs. The Helm timeout and the log use the
// high figure. The refusal does not: it compares the measured figure plus the
// whole wait for runs (Needed) with the longest window. The high figure is a
// margin for the timeout; refusing on it would turn away an installation that the
// measured rates fit (about 1,900 projects fit the default bound of four hours,
// and the high figure is over it from about 1,800).
const (
	// A server-side copy of objects, with many workers: 1 million an hour.
	objectsPerSecond = 280
	// The vector stamp is throttled by design to about 20,000 points a second.
	pointsPerSecond = 20000
	// A database copy with FILE_COPY, and the conversion that rewrites tables.
	databaseCopyBytesPerSecond = 100 << 20
	conversionBytesPerSecond   = 25 << 20
	// The migrations of the copy and the conversion, for each project (measured).
	migrationSecondsPerProject  = 2.5
	conversionSecondsPerProject = 2.2
	// How much slower than the measured rates the high figure takes them.
	slowerNumerator   = 3
	slowerDenominator = 2
	// Allowance after the swap, in the Helm timeout: the new manifests roll out,
	// then the start step of wave 0, the start step of wave 1 and the open step
	// each end in the normal case in about 5 minutes (pull, rollout, ready; the
	// first install of the servers is the slow one), 15 minutes in all, and one of
	// them may run once more (backoffLimit 1) for 5 more. It replaces the 10
	// minutes that stood for the open step alone, so a small installation gets 10
	// more minutes of timeout and no more: the rest of the sum is its window.
	afterSwapAllowance = 20 * time.Minute
	// Fixed work: stop, proofs, swap, open, checks, verify (2 min 44 s measured).
	fixedWindow = 10 * time.Minute
	// A copy may not exceed this many times the size of the original (2.5x).
	copyLimitNumerator   = 5
	copyLimitDenominator = 2
	// How many units run at once, and the allowance for the write-ahead log.
	parallelUnits = 8
	walAllowance  = 10 // percent of the database size
)

// WindowEstimate is the plan that A2 logs before anything stops.
type WindowEstimate struct {
	// Low is the short end of the range: the measured rates, and no wait for
	// open runs.
	Low time.Duration
	// Window is the long end, the one the Helm timeout and the log use: the
	// rates one and a half times slower, and the whole wait for open runs.
	Window time.Duration
	// Needed is what the refusal compares with the longest window: the measured
	// figure (Low) plus the whole wait for open runs.
	Needed time.Duration
	// HelmTimeout is the --timeout that fits: the window, the probes and a
	// margin, rounded up to five minutes. It is a string like "75m".
	HelmTimeout string
	// DiskBytes is the space that the copy and the conversion need: 1x the
	// database, 2x the sum of the largest units that run at once, and the log.
	DiskBytes int64
	// CopyLimitBytes is where the job stops cleanly: the copy may not be larger
	// than 2.5x the original. Free disk cannot be read through SQL on most
	// services, so this is the rule that a value-free check can keep.
	CopyLimitBytes int64
}

// EstimateWindow computes the plan from what the survey read.
func EstimateWindow(s Survey, b Bounds) WindowEstimate {
	var total int64
	for _, n := range s.DatabaseBytes {
		total += n
	}
	units := append([]int64(nil), s.LargestUnits...)
	sort.Slice(units, func(i, j int) bool { return units[i] > units[j] })
	var peak int64
	for i := 0; i < len(units) && i < parallelUnits; i++ {
		peak += units[i]
	}
	disk := total + 2*peak + total*walAllowance/100
	limit := total * copyLimitNumerator / copyLimitDenominator

	copySeconds := float64(total) / databaseCopyBytesPerSecond
	convertSeconds := float64(total) / conversionBytesPerSecond
	files := time.Duration(float64(s.Objects)/objectsPerSecond) * time.Second
	points := time.Duration(float64(s.Points)/pointsPerSecond) * time.Second
	// The object pass and the vector stamp run side by side. Nothing waits for the
	// upload addresses that old servers gave out (see package stored).
	stored := max(files, points)
	// The conversion follows the larger of the two: the bytes it rewrites, and
	// the projects it converts one schema at a time.
	byBytes := time.Duration(convertSeconds*1.5) * time.Second
	byProjects := time.Duration(float64(s.Projects)*conversionSecondsPerProject) * time.Second
	conversion := max(byBytes, byProjects)
	migrations := time.Duration(float64(s.Projects)*migrationSecondsPerProject) * time.Second
	copying := time.Duration(copySeconds) * time.Second

	low := fixedWindow + copying + migrations + conversion + stored
	slower := func(d time.Duration) time.Duration { return d * slowerNumerator / slowerDenominator }
	window := fixedWindow + copying + slower(migrations+conversion+stored) + b.RunsDrain

	need := window + b.PhaseA + afterSwapAllowance
	minutes := int((need+5*time.Minute-1)/(5*time.Minute)) * 5
	return WindowEstimate{
		Low:            low,
		Needed:         low + b.RunsDrain,
		Window:         window,
		HelmTimeout:    fmt.Sprintf("%dm", minutes),
		DiskBytes:      disk,
		CopyLimitBytes: limit,
	}
}

// Range is the estimate as people read it: "1h33m to 2h24m". The long end is
// what the Helm timeout uses.
func (e WindowEstimate) Range() string {
	return fmt.Sprintf("%s to %s", e.Low.Round(time.Minute), e.Window.Round(time.Minute))
}
