package securitysignal

// The window sweeper (ADR-0058 decision 4 step 4, story E0.5b, issue #2629).
//
// A window must always end in a summary, even when the replica that received
// its signals is killed. Every Main replica runs a sweeper; nothing lives in
// memory, so a replica that stops loses nothing and another replica's sweep
// finds the expired window.
//
// One sweep:
//
//  1. closes, in one statement, the expired windows that folded nothing
//     (count 0): a window of one signal has no summary. The rows are claimed
//     with FOR UPDATE SKIP LOCKED, so the statement never waits on a row;
//  2. reads up to Batch expired windows that folded signals, and for each,
//     in its own transaction: locks the partition head (the order every
//     writer takes: partition head, then window row), claims the window with
//     FOR UPDATE SKIP LOCKED where it is still open, writes the summary
//     through ingest (Input.Summary) and marks the window closed with the
//     summary's ledger id. The summary and the close commit together: a
//     window stays open until its summary is committed, and a failed
//     summary leaves the window for the next sweep (counted as failed);
//  3. prunes the rule counters and fires no rule window can count any more
//     (rules.Prune, handed in as Config.Prune: package rules imports this
//     one), at most once per PruneEvery: the rows it removes are 7 days old.
//
// A window whose summary fails is retried with a backoff (the interval,
// doubled per failure, at most MaxSweepBackoff) and left out of the
// candidates meanwhile, so failing windows never take the whole batch and
// starve newer ones. A window ingest refuses (ErrRejected) MaxSummaryRejects
// times in a row, for a reason a retry does not cure, is closed with no
// summary (closed_no_summary). A database failure and a missing deployment
// key (key_missing: the key loaders reload it) are retried without limit.
// The backoff lives in the replica's memory: a restart only retries sooner.
//
// A window is expired once its end lies Grace before the sweeper's clock:
// the grace covers clock skew between replicas, whose ingest clocks pick the
// window. A late signal for a window the sweeper already closed is stored as
// its own ledger row (coalesce.go).
//
// Two sweepers never write two summaries for one window: the claim re-reads
// closed_at under the row lock, and the summary's event id is derived from
// the window, so even a retry after an unknown commit outcome finds the
// stored summary (a duplicate) instead of writing a second one.
//
// The sweeper does database work only: no network call is made while a
// transaction is open. Owner decisions (2026-12-03, reversible): interval
// default 5 s, lower bound 1 s; grace default 10 s, lower bound 0. The chart
// key is E0.10b's (#2635); no environment variable is read here.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Sweeper defaults and bounds (owner decisions of 2026-12-03).
const (
	DefaultSweepInterval = 5 * time.Second
	MinSweepInterval     = time.Second
	DefaultSweepGrace    = 10 * time.Second
	DefaultSweepBatch    = 100
	// PruneEvery is the shortest time between two prunes of the rule state.
	PruneEvery = time.Minute
	// MaxSweepBackoff caps the wait before a failed window is tried again.
	MaxSweepBackoff = 5 * time.Minute
	// MaxSummaryRejects is how many refusals in a row close a window with no
	// summary.
	MaxSummaryRejects = 5
)

// SweeperDB is what the sweeper runs on: a pool.
type SweeperDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// PruneFunc deletes rule state no window can count any more (rules.Prune).
type PruneFunc func(ctx context.Context, db SweeperDB, now time.Time) error

// SweeperConfig builds a Sweeper.
type SweeperConfig struct {
	DB SweeperDB
	// Ingester writes the summaries; it must not be nil.
	Ingester *Ingester
	// Interval between sweeps: DefaultSweepInterval when zero, raised to
	// MinSweepInterval when below it.
	Interval time.Duration
	// Grace past a window's end before it is swept: DefaultSweepGrace when
	// zero, 0 when negative.
	Grace time.Duration
	// Batch bounds the windows summarised per sweep: DefaultSweepBatch when
	// zero or negative.
	Batch int
	// Now is the sweeper's clock; nil means time.Now. Tests set it.
	Now func() time.Time
	// Prune runs once per sweep after the windows; nil means none.
	Prune  PruneFunc
	Meter  metric.Meter
	Logger *slog.Logger
}

// Sweeper closes expired coalescing windows.
type Sweeper struct {
	db       SweeperDB
	ingester *Ingester
	interval time.Duration
	grace    time.Duration
	batch    int
	now      func() time.Time
	prune    PruneFunc
	logger   *slog.Logger
	counter  metric.Int64Counter

	mu        sync.Mutex
	failures  map[objectids.ObjectID]windowFailure
	lastPrune time.Time
}

// windowFailure is the backoff of one window whose summary failed.
type windowFailure struct {
	rejects  int // refusals in a row (ErrRejected)
	attempts int // failures in a row, of any kind
	next     time.Time
}

// NewSweeper builds a sweeper.
func NewSweeper(cfg SweeperConfig) (*Sweeper, error) {
	if cfg.DB == nil || cfg.Ingester == nil {
		return nil, errors.New("security signal window sweeper needs a database and an ingester")
	}
	switch {
	case cfg.Interval == 0:
		cfg.Interval = DefaultSweepInterval
	case cfg.Interval < MinSweepInterval:
		cfg.Interval = MinSweepInterval
	}
	switch {
	case cfg.Grace == 0:
		cfg.Grace = DefaultSweepGrace
	case cfg.Grace < 0:
		cfg.Grace = 0
	}
	if cfg.Batch <= 0 {
		cfg.Batch = DefaultSweepBatch
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Meter == nil {
		cfg.Meter = otel.Meter("elitea-main")
	}
	counter, err := cfg.Meter.Int64Counter(metricWindowSweep,
		metric.WithDescription("Coalescing windows the sweeper handled, by result (summarized, closed_empty, closed_no_summary, failed)."))
	if err != nil {
		counter = nil
	}
	return &Sweeper{
		db: cfg.DB, ingester: cfg.Ingester, interval: cfg.Interval, grace: cfg.Grace, batch: cfg.Batch,
		now: cfg.Now, prune: cfg.Prune, logger: cfg.Logger, counter: counter,
		failures: map[objectids.ObjectID]windowFailure{},
	}, nil
}

// metricWindowSweep counts the windows a sweep handled. The Prometheus
// exporter writes it as elitea_security_signal_window_sweep_total. result
// is summarized (a summary was written and the window closed), closed_empty
// (a window of one signal, closed with no summary), closed_no_summary (the
// first row is gone or the type is no longer registered: closed, the window
// row keeps its count) or failed (the window stays open for the next sweep).
const metricWindowSweep = "elitea.security_signal.window_sweep"

// Results of the window sweep counter.
const (
	sweepSummarized      = "summarized"
	sweepClosedEmpty     = "closed_empty"
	sweepClosedNoSummary = "closed_no_summary"
	sweepFailed          = "failed"
)

func (s *Sweeper) count(ctx context.Context, result string, n int64) {
	if s.counter == nil || n == 0 {
		return
	}
	s.counter.Add(context.WithoutCancel(ctx), n, metric.WithAttributes(attribute.String("result", result)))
}

// Interval is the time between sweeps.
func (s *Sweeper) Interval() time.Duration { return s.interval }

// Grace is the time past a window's end before it is swept.
func (s *Sweeper) Grace() time.Duration { return s.grace }

// Run sweeps every Interval until ctx is cancelled, and returns nil then. A
// failed sweep is logged and the next one retries.
func (s *Sweeper) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		if _, err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
			s.logger.WarnContext(ctx, "security signal window sweep failed; the next sweep retries", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// SweepResult says what one sweep did.
type SweepResult struct {
	Summarized      int
	ClosedEmpty     int
	ClosedNoSummary int
	Failed          int
}

// closeEmptySQL closes expired windows that folded nothing. SKIP LOCKED: a
// row a writer holds is left for the next sweep, so the statement never
// waits while holding other rows.
const closeEmptySQL = `
UPDATE elitea_runtime.security_signal_windows
   SET closed_at = $2, updated_at = clock_timestamp()
 WHERE id IN (
    SELECT id FROM elitea_runtime.security_signal_windows
     WHERE closed_at IS NULL AND window_end <= $1 AND count = 0
     ORDER BY window_end, id
     LIMIT $3
       FOR UPDATE SKIP LOCKED)`

// expiredSQL lists expired windows that folded signals. The partial index
// security_signal_windows_open_end_idx (0296) serves it.
// $3 are the windows waiting for their backoff.
const expiredSQL = `
SELECT id, partition FROM elitea_runtime.security_signal_windows
 WHERE closed_at IS NULL AND window_end <= $1 AND count > 0
   AND NOT (id = ANY ($3::uuid[]))
 ORDER BY window_end, id
 LIMIT $2`

// claimSQL claims one window still open and expired, with its first row.
const claimSQL = `
SELECT w.id, w.window_key, w.window_start, w.partition,
       coalesce(w.project_id, '00000000-0000-0000-0000-000000000000'::uuid), w.signal_type,
       w.first_event_id::text, w.first_seen, w.last_seen, w.count, w.folded_event_ids::text[],
       s.canonical, s.client_key
  FROM elitea_runtime.security_signal_windows w
  LEFT JOIN elitea_runtime.security_signals s ON s.event_id = w.first_event_id
 WHERE w.id = $1 AND w.closed_at IS NULL AND w.window_end <= $2
   FOR UPDATE OF w SKIP LOCKED`

const closeWindowSQL = `
UPDATE elitea_runtime.security_signal_windows
   SET closed_at = $2, summary_signal_id = $3, updated_at = clock_timestamp()
 WHERE id = $1 AND closed_at IS NULL`

// Sweep runs one sweep. The error is the first database failure that
// stopped it; windows already handled stay handled.
func (s *Sweeper) Sweep(ctx context.Context) (SweepResult, error) {
	var res SweepResult
	now := s.now().UTC()
	cutoff := now.Add(-s.grace)
	tag, err := s.db.Exec(ctx, closeEmptySQL, cutoff, now, s.batch)
	if err != nil {
		return res, fmt.Errorf("close empty security signal windows: %w", err)
	}
	res.ClosedEmpty = int(tag.RowsAffected())
	s.count(ctx, sweepClosedEmpty, tag.RowsAffected())

	type candidate struct {
		id        objectids.ObjectID
		partition string
	}
	if s.ingester.StoreDisabled() {
		// The store switch is off: a summary of a non-floor window would be
		// refused, and closing the window without it would lose the
		// repeats it holds. The windows wait, and are summarised once the
		// switch is on again.
		return s.pruneAfterSweep(ctx, res, now)
	}
	rows, err := s.db.Query(ctx, expiredSQL, cutoff, s.batch, objectids.PGs(s.waiting(now)))
	if err != nil {
		return res, fmt.Errorf("list expired security signal windows: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (candidate, error) {
		var c candidate
		return c, r.Scan(&c.id, &c.partition)
	})
	if err != nil {
		return res, fmt.Errorf("list expired security signal windows: %w", err)
	}
	for _, c := range candidates {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		result, err := s.sweepOne(ctx, c.id, c.partition, now, cutoff, s.givesUp(c.id))
		switch result {
		case "":
			// Another sweeper had it.
			s.forget(c.id)
			continue
		case sweepSummarized:
			res.Summarized++
			s.forget(c.id)
		case sweepClosedNoSummary:
			res.ClosedNoSummary++
			s.forget(c.id)
		case sweepFailed:
			res.Failed++
			s.backOff(c.id, now, givingUpRefusal(err))
			// Ids only: the window and its partition.
			s.logger.WarnContext(ctx, "security signal window summary not written; the window is retried after a backoff",
				"window_id", c.id, "partition", c.partition, "error", err)
		}
		s.count(ctx, result, 1)
	}
	return s.pruneAfterSweep(ctx, res, now)
}

// pruneAfterSweep runs the prune when it is due and returns res.
func (s *Sweeper) pruneAfterSweep(ctx context.Context, res SweepResult, now time.Time) (SweepResult, error) {
	if s.prune != nil && s.pruneDue(now) {
		if err := s.prune(ctx, s.db, now); err != nil {
			return res, err
		}
	}
	return res, nil
}

// givingUpRefusal reports a refusal that counts toward MaxSummaryRejects:
// any ingest refusal but a missing deployment key, which the key loaders
// cure (keys.Set reloads the files), so the window waits for the key with a
// backoff and is never closed for it.
func givingUpRefusal(err error) bool {
	var re *RejectError
	return errors.As(err, &re) && re.Reason != ReasonKeyMissing
}

// waiting lists the windows whose backoff has not run out.
func (s *Sweeper) waiting(now time.Time) []objectids.ObjectID {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []objectids.ObjectID{}
	for id, f := range s.failures {
		if now.Before(f.next) {
			out = append(out, id)
		}
	}
	return out
}

// givesUp reports a window ingest refused MaxSummaryRejects-1 times in a
// row: one more refusal closes it with no summary.
func (s *Sweeper) givesUp(id objectids.ObjectID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failures[id].rejects >= MaxSummaryRejects-1
}

func (s *Sweeper) forget(id objectids.ObjectID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failures, id)
}

// backOff records a failure of window id: the next try waits the interval
// doubled per failure in a row, at most MaxSweepBackoff.
func (s *Sweeper) backOff(id objectids.ObjectID, now time.Time, rejected bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.failures[id]
	f.attempts++
	if rejected {
		f.rejects++
	} else {
		f.rejects = 0
	}
	wait := s.interval
	for n := 1; n < f.attempts && wait < MaxSweepBackoff; n++ {
		wait *= 2
	}
	f.next = now.Add(min(wait, MaxSweepBackoff))
	s.failures[id] = f
}

// pruneDue reports whether PruneEvery has passed since the last prune, and
// if so takes the turn.
func (s *Sweeper) pruneDue(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.lastPrune.IsZero() && now.Sub(s.lastPrune) < PruneEvery {
		return false
	}
	s.lastPrune = now
	return true
}

// sweepOne summarises and closes one window in its own transaction. result
// is empty when another sweeper had it.
//
// giveUp: a refusal by ingest closes the window with no summary (it was
// refused MaxSummaryRejects-1 times already).
func (s *Sweeper) sweepOne(ctx context.Context, id objectids.ObjectID, partition string, now, cutoff time.Time, giveUp bool) (result string, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Partition head first, then the window row: the order of every
		// writer (coalesce.go), so the sweeper adds no deadlock.
		if err := s.ingester.appender.lockPartitionHead(ctx, tx, partition); err != nil {
			return err
		}
		var w sweptWindow
		err := tx.QueryRow(ctx, claimSQL, id, cutoff).Scan(&w.id, &w.key, &w.start, &w.partition, &w.projectID,
			&w.signalType, &w.firstEventID, &w.firstSeen, &w.lastSeen, &w.count, &w.folded, &w.canonical, &w.clientKey)
		if errors.Is(err, pgx.ErrNoRows) {
			// Another sweeper closed it, or holds it.
			return nil
		}
		if err != nil {
			return fmt.Errorf("claim security signal window: %w", err)
		}
		var summaryID *int64
		in, err := summaryInput(w)
		switch {
		case errors.Is(err, errNoFirstRow):
			result = sweepClosedNoSummary
		case err != nil:
			return err
		default:
			row, _, err := s.ingester.IngestWithOutcome(ctx, tx, in)
			var re *RejectError
			switch {
			case errors.As(err, &re) && (re.Reason == "type" || giveUp):
				// The type left the registry, or ingest keeps refusing
				// the summary: close the window with no summary (its row
				// keeps the count).
				result = sweepClosedNoSummary
			case err != nil:
				return err
			default:
				summaryID, result = &row.ID, sweepSummarized
			}
		}
		if _, err := tx.Exec(ctx, closeWindowSQL, w.id, now, summaryID); err != nil {
			return fmt.Errorf("close security signal window: %w", err)
		}
		return nil
	})
	if err != nil {
		return sweepFailed, err
	}
	return result, nil
}
