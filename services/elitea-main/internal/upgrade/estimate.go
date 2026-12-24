package upgrade

import (
	"fmt"
	"sort"
	"time"
)

// The speeds below are a plan and not a measurement: the repository holds no
// measurement of the copy of objects or of the stamp of vectors. A nightly job
// on seeded large data records the window table, and the estimate is checked
// against it. They are set to be on the slow side, so that an estimate is
// rather long than short.
const (
	// A server-side copy of objects, with many workers: 1 million an hour.
	objectsPerSecond = 280
	// The vector stamp is throttled by design to about 20,000 points a second.
	pointsPerSecond = 20000
	// A database copy with FILE_COPY, and the conversion that rewrites tables.
	databaseCopyBytesPerSecond = 100 << 20
	conversionBytesPerSecond   = 25 << 20
	// Fixed work: stop, proofs, swap, open, checks.
	fixedWindow = 10 * time.Minute
	// The wait for upload addresses that old servers gave out is a plain 15
	// minutes plus a margin; it runs while the other work runs.
	uploadAddressWait = 15 * time.Minute
	// A copy may not exceed this many times the size of the original (2.5x).
	copyLimitNumerator   = 5
	copyLimitDenominator = 2
	// How many units run at once, and the allowance for the write-ahead log.
	parallelUnits = 8
	walAllowance  = 10 // percent of the database size
)

// WindowEstimate is the plan that A2 logs before anything stops.
type WindowEstimate struct {
	// Window is the estimated length of the window.
	Window time.Duration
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
	// The object pass and the vector stamp run side by side; the wait for upload
	// addresses runs beside the copy and the migrations.
	stored := max(files, points)
	prepare := time.Duration(copySeconds+convertSeconds) * time.Second
	wait := uploadAddressWait + b.GrantMargin
	window := fixedWindow + max(prepare, wait) + stored + time.Duration(convertSeconds)*time.Second/2

	need := window + b.PhaseA + 10*time.Minute
	minutes := int((need+5*time.Minute-1)/(5*time.Minute)) * 5
	return WindowEstimate{
		Window:         window,
		HelmTimeout:    fmt.Sprintf("%dm", minutes),
		DiskBytes:      disk,
		CopyLimitBytes: limit,
	}
}
