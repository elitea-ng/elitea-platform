// Package processedevents bounds gateway.processed_event_ids, the ledger that
// makes a spend delta count once (ADR-0078, issue 4872).
//
// Two writers claim a row in the table: the budget write-back consumer, in the
// same transaction as the accumulator it updates, and the gateway's outage
// path. A claim that already exists tells the writer that the money of that
// event is durable, so it adds nothing. Before this package nothing deleted a
// row, and the table grew by one row for every billed delta for ever.
//
// THE WINDOW. A delta can be seen again only while its message is still in the
// stream GATEWAY_BUDGET_DELTAS, and a message leaves the stream at its MaxAge
// at the latest (the consumer has MaxDeliver -1, so the age is the only bound
// of a deferred delta). A row is claimed no earlier than the publish and no
// later than the last delivery, so the last possible redelivery of an event
// comes at most MaxAge after its row was written. The sweeper deletes only a
// row older than the larger of 14 days and twice that MaxAge, so a row is
// always there for the whole time its event can come again. The two-fold
// margin covers a MaxAge that an operator raises later: the messages that are
// in the stream at that moment are older than the old, shorter MaxAge.
//
// A stream with no age limit has no last redelivery. The sweeper then deletes
// nothing and counts a refusal, which an alert reports.
//
// The age comes from the stream (read through the write-back NATS connection)
// when the scheduler's NATS identity may read it, and from the setting
// ELITEA_PROCESSED_EVENTS_STREAM_MAX_AGE (the chart renders the stream's own
// value into it). When both are known the larger one counts.
//
// It is one table with one primary key, never partitioned by time: a primary
// key of a partitioned table has to contain the partition column, and a delta
// redelivered across a partition border would then count twice.
//
// Deletes are batched (FOR UPDATE SKIP LOCKED, a second replica is harmless),
// paused between batches, bounded per pass and stopped by the maintenance
// switch, the pattern of internal/deadletterretention. The sweeper starts its
// work only when the index on processed_at exists: without it each batch
// would read the whole table.
package processedevents

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
)

// Pass bounds and the window rule.
const (
	DefaultInterval   = 10 * time.Minute
	DefaultBatchSize  = 5000
	DefaultMaxBatches = 200
	DefaultPause      = 50 * time.Millisecond
	// MinimumWindow is the shortest time a row is kept.
	MinimumWindow = 14 * 24 * time.Hour
)

// The reasons a pass deletes nothing for, as the refusal counter labels them.
const (
	ReasonUnbounded  = "stream_unbounded"
	ReasonNoIndex    = "index_missing"
	ReasonBadSetting = "setting_invalid"
)

var refusalReasons = []string{ReasonUnbounded, ReasonNoIndex, ReasonBadSetting}

// Store is the slice of *pgxpool.Pool the sweeper uses.
type Store interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Gate reports whether the platform is in a maintenance window.
type Gate func(ctx context.Context) bool

// StreamMaxAge reads the MaxAge of GATEWAY_BUDGET_DELTAS. A zero age is a
// stream without a limit. An error means "could not be read" (the scheduler's
// NATS identity may not read stream info, or NATS is down).
type StreamMaxAge func(ctx context.Context) (time.Duration, error)

// Config bounds one pass.
type Config struct {
	// SettingMaxAge is the text of ELITEA_PROCESSED_EVENTS_STREAM_MAX_AGE.
	// Empty is "not set": when the stream age cannot be read either, nothing
	// is deleted (no age is assumed). "0" is a stream without a limit.
	SettingMaxAge string
	Interval      time.Duration
	BatchSize     int
	MaxBatches    int
	Pause         time.Duration
}

// Stats is what one pass did.
type Stats struct {
	Suppressed bool
	// Refused is the reason nothing was deleted, or "".
	Refused string
	Deleted int64
	// Window is the retention that applied.
	Window time.Duration
	// Drained is false when the pass hit MaxBatches with old rows left.
	Drained bool
}

// Sweeper deletes the rows past the window.
type Sweeper struct {
	store  Store
	gate   Gate
	age    StreamMaxAge
	cfg    Config
	logger *slog.Logger
	now    func() time.Time
}

// New builds a sweeper. age may be nil (only the setting counts).
func New(store Store, gate Gate, age StreamMaxAge, cfg Config, logger *slog.Logger) (*Sweeper, error) {
	if store == nil {
		return nil, errors.New("processed-events retention needs a store")
	}
	if gate == nil {
		return nil, errors.New("processed-events retention needs a maintenance gate")
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultBatchSize
	}
	if cfg.MaxBatches <= 0 {
		cfg.MaxBatches = DefaultMaxBatches
	}
	switch {
	case cfg.Pause == 0:
		cfg.Pause = DefaultPause
	case cfg.Pause < 0:
		cfg.Pause = 0 // no pause (tests)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Sweeper{store: store, gate: gate, age: age, cfg: cfg, logger: logger, now: time.Now}, nil
}

// Interval is how often a pass starts.
func (s *Sweeper) Interval() time.Duration { return s.cfg.Interval }

// ParseMaxAge reads a stream age the way the nats CLI and the bootstrap Job
// write it: a Go duration, or whole days and weeks ("14d", "2w"). "0" and a
// negative value are a stream without a limit (returned as 0).
func ParseMaxAge(text string) (time.Duration, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, errors.New("max age is empty")
	}
	for suffix, unit := range map[string]time.Duration{"d": 24 * time.Hour, "w": 7 * 24 * time.Hour} {
		if number, ok := strings.CutSuffix(text, suffix); ok {
			n, err := strconv.ParseInt(number, 10, 32)
			if err != nil {
				return 0, fmt.Errorf("max age %q: %w", text, err)
			}
			if n <= 0 {
				return 0, nil
			}
			return time.Duration(n) * unit, nil
		}
	}
	if text == "0" || text == "-1" {
		return 0, nil
	}
	d, err := time.ParseDuration(text)
	if err != nil {
		return 0, fmt.Errorf("max age %q: %w", text, err)
	}
	if d <= 0 {
		return 0, nil
	}
	return d, nil
}

// Window is the retention for a stream age: the larger of 14 days and twice
// the age. A zero age (no limit) has no window; the caller must not delete.
func Window(maxAge time.Duration) time.Duration {
	return max(MinimumWindow, 2*maxAge)
}

// resolveAge returns the stream age that counts and whether it is bounded.
// ok=false with a reason means: delete nothing.
func (s *Sweeper) resolveAge(ctx context.Context) (age time.Duration, reason string) {
	var known []time.Duration
	if s.age != nil {
		a, err := s.age(ctx)
		switch {
		case err != nil:
			s.logger.Debug("processedevents: the stream age could not be read; the setting counts", "err", err)
		case a <= 0:
			return 0, ReasonUnbounded
		default:
			known = append(known, a)
		}
	}
	if strings.TrimSpace(s.cfg.SettingMaxAge) == "" {
		// Not set. The stream age is the only thing that can say how long a
		// delta can wait; no age is assumed.
		if len(known) == 0 {
			s.logger.Error("processedevents: the stream age could not be read and ELITEA_PROCESSED_EVENTS_STREAM_MAX_AGE is not set; deleting nothing")
			return 0, ReasonBadSetting
		}
		return known[0], ""
	}
	setting, err := ParseMaxAge(s.cfg.SettingMaxAge)
	switch {
	case err != nil && len(known) == 0:
		s.logger.Error("processedevents: ELITEA_PROCESSED_EVENTS_STREAM_MAX_AGE is not a duration and the stream age could not be read; deleting nothing", "err", err)
		return 0, ReasonBadSetting
	case err != nil:
		s.logger.Warn("processedevents: ELITEA_PROCESSED_EVENTS_STREAM_MAX_AGE is not a duration; the stream age counts", "err", err)
	case setting == 0:
		return 0, ReasonUnbounded
	default:
		known = append(known, setting)
	}
	return slicesMax(known), ""
}

func slicesMax(values []time.Duration) time.Duration {
	out := values[0]
	for _, v := range values[1:] {
		out = max(out, v)
	}
	return out
}

const indexPresentSQL = `
SELECT EXISTS (
    SELECT 1
      FROM pg_index AS i
      JOIN pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
     WHERE i.indrelid = to_regclass('gateway.processed_event_ids')
       AND a.attname = 'processed_at'
       AND i.indisvalid AND i.indisready AND i.indpred IS NULL AND i.indexprs IS NULL)`

// deleteBatchSQL deletes one batch of the rows older than $1 ($2 batch size).
const deleteBatchSQL = `
WITH doomed AS (
    SELECT event_id
      FROM gateway.processed_event_ids
     WHERE processed_at < $1::timestamptz
     ORDER BY processed_at
     LIMIT $2
       FOR UPDATE SKIP LOCKED
)
DELETE FROM gateway.processed_event_ids AS victim USING doomed WHERE victim.event_id = doomed.event_id`

const oldestSQL = `SELECT EXTRACT(EPOCH FROM now() - min(processed_at))::float8 FROM gateway.processed_event_ids`

// Sweep runs one pass.
func (s *Sweeper) Sweep(ctx context.Context) (Stats, error) {
	stats := Stats{Drained: true}
	if s.gate(ctx) {
		stats.Suppressed = true
		return stats, nil
	}
	var present bool
	if err := s.store.QueryRow(ctx, indexPresentSQL).Scan(&present); err != nil {
		return stats, fmt.Errorf("processed-events retention: probe the index: %w", err)
	}
	if !present {
		return s.refuse(stats, ReasonNoIndex), nil
	}
	age, reason := s.resolveAge(ctx)
	if reason != "" {
		s.recordOldest(ctx)
		return s.refuse(stats, reason), nil
	}
	stats.Window = Window(age)
	cutoff := s.now().UTC().Add(-stats.Window)
	drained := false
	for batch := 0; batch < s.cfg.MaxBatches; batch++ {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		tag, err := s.store.Exec(ctx, deleteBatchSQL, cutoff, s.cfg.BatchSize)
		if err != nil {
			metrics.addDeleted(stats.Deleted)
			return stats, fmt.Errorf("processed-events retention: delete a batch: %w", err)
		}
		stats.Deleted += tag.RowsAffected()
		if tag.RowsAffected() < int64(s.cfg.BatchSize) {
			drained = true
			break
		}
		if s.cfg.Pause > 0 {
			select {
			case <-ctx.Done():
				metrics.addDeleted(stats.Deleted)
				return stats, ctx.Err()
			case <-time.After(s.cfg.Pause):
			}
		}
	}
	stats.Drained = drained
	metrics.addDeleted(stats.Deleted)
	s.recordOldest(ctx)
	return stats, nil
}

func (s *Sweeper) refuse(stats Stats, reason string) Stats {
	stats.Refused = reason
	metrics.addRefusal(reason)
	return stats
}

// recordOldest reads the age of the oldest row for the gauge (best effort: the
// index on processed_at answers min() from its first entry).
func (s *Sweeper) recordOldest(ctx context.Context) {
	var seconds *float64
	if err := s.store.QueryRow(ctx, oldestSQL).Scan(&seconds); err != nil {
		if ctx.Err() == nil {
			s.logger.Debug("processedevents: the oldest row could not be read", "err", err)
		}
		return
	}
	if seconds == nil {
		metrics.setOldest(0)
		return
	}
	metrics.setOldest(*seconds)
}

// Pass is the routines.Pass of the sweeper.
func (s *Sweeper) Pass(ctx context.Context) (string, error) {
	passCtx, cancel := context.WithTimeout(ctx, max(s.cfg.Interval/2, time.Minute))
	defer cancel()
	stats, err := s.Sweep(passCtx)
	switch {
	case stats.Suppressed:
		s.logger.Info("processedevents: maintenance mode is active; not sweeping")
		return routines.OutcomeMaintenance, nil
	case err != nil:
		s.logger.Error("processedevents: sweep pass failed", "err", err, "deleted", stats.Deleted)
		return routines.OutcomeError, err
	case stats.Refused != "":
		s.logger.Error("processedevents: nothing deleted; the dedup ledger keeps every row until this is fixed",
			"reason", stats.Refused)
		return routines.OutcomeOK, nil
	}
	s.logger.Info("processedevents: sweep pass complete",
		"deleted", stats.Deleted, "window", stats.Window.String(), "drained", stats.Drained)
	if !stats.Drained {
		s.logger.Warn("processedevents: the pass hit its batch ceiling with rows past the window left",
			"max_batches", s.cfg.MaxBatches, "batch_size", s.cfg.BatchSize)
	}
	return routines.OutcomeOK, nil
}

// MetricFamilies are the families WriteMetricsText writes, name to type,
// pinned by the scheduler's metrics golden test.
var MetricFamilies = map[string]string{
	"elitea_processed_events_deleted_total":          "counter",
	"elitea_processed_events_oldest_row_age_seconds": "gauge",
	"elitea_processed_events_sweep_refused_total":    "counter",
}

type sweepMetrics struct {
	mu       sync.Mutex
	deleted  int64
	oldest   float64
	oldestOK bool
	refused  map[string]int64
}

var metrics = newSweepMetrics()

// newSweepMetrics pre-creates every refusal series at 0, so the first refusal
// is an increase and not a series that appears at 1.
func newSweepMetrics() *sweepMetrics {
	m := &sweepMetrics{refused: map[string]int64{}}
	for _, reason := range refusalReasons {
		m.refused[reason] = 0
	}
	return m
}

func (m *sweepMetrics) addDeleted(n int64) {
	if n == 0 {
		return
	}
	m.mu.Lock()
	m.deleted += n
	m.mu.Unlock()
}

func (m *sweepMetrics) addRefusal(reason string) {
	m.mu.Lock()
	m.refused[reason]++
	m.mu.Unlock()
}

func (m *sweepMetrics) setOldest(seconds float64) {
	m.mu.Lock()
	m.oldest, m.oldestOK = seconds, true
	m.mu.Unlock()
}

func (m *sweepMetrics) render(w io.Writer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, _ = io.WriteString(w, "# HELP elitea_processed_events_deleted_total Dedup ledger rows (gateway.processed_event_ids) deleted past their window.\n")
	_, _ = io.WriteString(w, "# TYPE elitea_processed_events_deleted_total counter\n")
	_, _ = io.WriteString(w, "elitea_processed_events_deleted_total "+strconv.FormatInt(m.deleted, 10)+"\n")
	_, _ = io.WriteString(w, "# HELP elitea_processed_events_oldest_row_age_seconds Age of the oldest row of the dedup ledger at the last pass.\n")
	_, _ = io.WriteString(w, "# TYPE elitea_processed_events_oldest_row_age_seconds gauge\n")
	if m.oldestOK {
		_, _ = io.WriteString(w, "elitea_processed_events_oldest_row_age_seconds "+strconv.FormatFloat(m.oldest, 'f', 0, 64)+"\n")
	}
	_, _ = io.WriteString(w, "# HELP elitea_processed_events_sweep_refused_total Passes that deleted nothing because the window could not be proven safe.\n")
	_, _ = io.WriteString(w, "# TYPE elitea_processed_events_sweep_refused_total counter\n")
	var refused strings.Builder
	for _, reason := range refusalReasons {
		fmt.Fprintf(&refused, "elitea_processed_events_sweep_refused_total{reason=%q} %d\n", reason, m.refused[reason])
	}
	_, _ = io.WriteString(w, refused.String())
}

// WriteMetricsText writes the families of this package in the Prometheus text
// format.
func WriteMetricsText(w io.Writer) { metrics.render(w) }
