package upgrade

import (
	"fmt"
	"strconv"
	"time"
)

// Bounds are the time limits of the upgrade. The Job itself has a large
// deadline; the program keeps these.
type Bounds struct {
	// PhaseA is the limit of the probes and the survey (900 s).
	PhaseA time.Duration
	// Window is the limit of the window, from the first writer stop to the end
	// of the swap (upgrade.window.maxSeconds, 14400 s). The run returns when the
	// rest of the work cannot fit.
	Window time.Duration
	// RunsDrain is how long to wait for open runs (upgrade.drain.runsSeconds, 600 s).
	RunsDrain time.Duration
	// AuditBound, AuditQuiet and CountersBound are the waits of B3 (900 s, 30 s, 300 s).
	AuditBound    time.Duration
	AuditQuiet    time.Duration
	CountersBound time.Duration
	// FenceProof is the limit of one fence stop and its proof (300 s).
	FenceProof time.Duration
	// WatchEvery is how often the watcher proves the fence (15 s).
	WatchEvery time.Duration
	// Heartbeat is how often the run record is touched (30 s).
	Heartbeat time.Duration
	// StaleHeartbeat is how old a heartbeat must be before the watchdog acts (10 min).
	StaleHeartbeat time.Duration
	// LockWait is how long a second instance waits for the run lock. It is the
	// longest a first instance can run.
	LockWait time.Duration
	// ClockMargin is how far the clock of the database may differ from the clock
	// of the job before the proof of the stored files is not trusted (60 s).
	ClockMargin time.Duration
	// KeepDays is how long the old databases and names are kept
	// (upgrade.keepDays, 14).
	KeepDays int
	// SwapBound is the limit of the swap. It is not part of the window: a swap
	// that the window cut in the middle would be the worst moment to stop.
	SwapBound time.Duration
	// Open is the limit of the post step: the writers back, ready, healthy (30 min).
	Open time.Duration
	// Return is the limit of one part of the return (30 min).
	Return time.Duration
	// Grace is the time that the process keeps after SIGTERM to write the record
	// (180 s in the Job).
	Grace time.Duration
}

// DefaultBounds are the values of the design.
func DefaultBounds() Bounds {
	return Bounds{
		PhaseA:         900 * time.Second,
		Window:         14400 * time.Second,
		RunsDrain:      600 * time.Second,
		AuditBound:     900 * time.Second,
		AuditQuiet:     30 * time.Second,
		CountersBound:  300 * time.Second,
		FenceProof:     300 * time.Second,
		WatchEvery:     15 * time.Second,
		Heartbeat:      30 * time.Second,
		StaleHeartbeat: 10 * time.Minute,
		LockWait:       14400*time.Second + 900*time.Second,
		ClockMargin:    60 * time.Second,
		KeepDays:       14,
		SwapBound:      10 * time.Minute,
		Open:           30 * time.Minute,
		Return:         30 * time.Minute,
		Grace:          180 * time.Second,
	}
}

// Environment variables of the three values that an operator may set.
const (
	EnvWindowMaxSeconds  = "ELITEA_UPGRADE_WINDOW_MAX_SECONDS"
	EnvDrainRunsSeconds  = "ELITEA_UPGRADE_DRAIN_RUNS_SECONDS"
	EnvKeepDays          = "ELITEA_UPGRADE_KEEP_DAYS"
	minWindowSeconds     = 600
	maxSecondsPerSetting = 7 * 24 * 3600
)

// BoundsFromEnv is DefaultBounds with the values of the environment. A value
// that is not a whole number in range is an error: it never turns a check off.
func BoundsFromEnv(lookup func(string) (string, bool)) (Bounds, error) {
	b := DefaultBounds()
	if v, ok := lookup(EnvWindowMaxSeconds); ok && v != "" {
		n, err := wholeNumber(EnvWindowMaxSeconds, v, minWindowSeconds, maxSecondsPerSetting)
		if err != nil {
			return b, err
		}
		b.Window = time.Duration(n) * time.Second
		b.LockWait = b.Window + b.PhaseA
	}
	if v, ok := lookup(EnvDrainRunsSeconds); ok && v != "" {
		n, err := wholeNumber(EnvDrainRunsSeconds, v, 0, 24*3600)
		if err != nil {
			return b, err
		}
		b.RunsDrain = time.Duration(n) * time.Second
	}
	if v, ok := lookup(EnvKeepDays); ok && v != "" {
		n, err := wholeNumber(EnvKeepDays, v, 1, 3650)
		if err != nil {
			return b, err
		}
		b.KeepDays = int(n)
	}
	return b, nil
}

func wholeNumber(name, value string, lo, hi int64) (int64, error) {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%w: %s must be a whole number from %d to %d", ErrUsage, name, lo, hi)
	}
	return n, nil
}

// DrainBounds is the part of the bounds that Drainer.Settle takes.
func (b Bounds) DrainBounds() DrainBounds {
	return DrainBounds{AuditBound: b.AuditBound, AuditQuiet: b.AuditQuiet, CountersBound: b.CountersBound}
}
