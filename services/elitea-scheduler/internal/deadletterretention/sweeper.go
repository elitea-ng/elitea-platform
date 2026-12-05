// Package deadletterretention bounds the growth of
// `elitea_runtime.audit_export_dead_letters` (ADR-0058 decision 7 "Export
// dead letters", issue #2483).
//
// A dead letter is the refused copy of an exported event: the event itself
// stays in its source table. It follows the retention of its source data
// class through the explicit table
// `elitea_runtime.audit_export_dead_letter_classes` (elitea-main shared
// 0310): admin_audit -> admin_audit, run_steps -> step_record,
// security_audit -> security_audit. Each class's maximum is resolved the way
// that class's own sweeper resolves it, so a dead letter never outlives, and
// never leaves before, the window its source rows have:
//
//   - admin_audit: the saved platform policy, else AUDIT_RETENTION_DAYS (the
//     audit sweeper's window; below its floor, or zero, keeps forever, as
//     that sweeper then does not run).
//   - security_audit: the saved platform policy, else
//     SECURITY_AUDIT_OUTBOX_RETENTION_DAYS (zero keeps forever). The class
//     allows "forever" and has no maximum by default, so these dead letters
//     are kept unless the operator sets one.
//   - any other class (step_record, and later security_signal): the platform
//     row whether or not an administrator saved it, as elitea-main's step
//     retention reads it. A class that takes project overrides
//     (step_record) applies the project's override to the dead letters of
//     that project, clamped as elitea-main's retention.Effective clamps it.
//
// A stream with no class row, or a class with no policy row, keeps its dead
// letters (nothing to apply); elitea-main's TestEveryRelayStreamHasADead-
// LetterClass keeps every relay stream mapped.
//
// Deletes are batched (FOR UPDATE SKIP LOCKED, so a second replica is
// harmless), bounded per pass, and paused while a maintenance window is
// active, the pattern of internal/syncretention. The age is
// dead_lettered_at: the moment the event was given up on, the only time
// every dead letter has (an undecodable record has no trustworthy event
// time).
//
// The table names are a database contract with elitea-main, which this module
// cannot import (internal/ of another module).
package deadletterretention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/retentionpolicy"
)

// Pass bounds.
const (
	DefaultInterval          = time.Hour
	DefaultBatchSize         = 1000
	DefaultMaxBatchesPerPass = 50
)

// The classes whose window falls back to a deployment setting until an
// administrator saves the platform row (retentionpolicy.NewReader).
const (
	classAdminAudit    = retentionpolicy.ClassAdminAudit
	classSecurityAudit = retentionpolicy.ClassSecurityAudit
)

// overrideFloors restates elitea-main's retention rules for the classes
// that take project overrides and can hold dead letters: the shortest
// maximum the class accepts (internal/domain/retention, classRules).
var overrideFloors = map[string]int{"step_record": 7}

// Store is the slice of *pgxpool.Pool the sweeper uses.
type Store interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Gate reports whether the platform is in a maintenance window
// (maintenance.(*Switch).Active).
type Gate func(ctx context.Context) bool

// Config bounds one pass and carries the deployment windows of the two audit
// classes (the same values their sweepers get).
type Config struct {
	// AdminAuditDays is AUDIT_RETENTION_DAYS; AdminAuditFloorDays the audit
	// sweeper's floor (a window below it keeps forever, as that sweeper
	// refuses to start).
	AdminAuditDays      int
	AdminAuditFloorDays int
	// SecurityAuditDays is SECURITY_AUDIT_OUTBOX_RETENTION_DAYS; zero keeps
	// forever.
	SecurityAuditDays int
	Interval          time.Duration
	BatchSize         int
	MaxBatchesPerPass int
}

// Stats is what one pass did.
type Stats struct {
	// Suppressed: a maintenance window stopped the pass before any work.
	Suppressed bool
	// Deleted counts dead letters removed per data class.
	Deleted map[string]int64
	// Kept lists the classes whose dead letters the policy keeps forever (or
	// that have no policy row).
	Kept []string
	// Drained is false when a class hit MaxBatchesPerPass with rows left.
	Drained bool
}

// Sweeper deletes expired export dead letters.
type Sweeper struct {
	store  Store
	gate   Gate
	cfg    Config
	logger *slog.Logger
	now    func() time.Time
	saved  func(class string) retentionpolicy.Reader
}

// New builds a sweeper.
func New(store Store, gate Gate, cfg Config, logger *slog.Logger) (*Sweeper, error) {
	if store == nil {
		return nil, errors.New("dead-letter retention needs a store")
	}
	if gate == nil {
		return nil, errors.New("dead-letter retention needs a maintenance gate")
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultBatchSize
	}
	if cfg.MaxBatchesPerPass <= 0 {
		cfg.MaxBatchesPerPass = DefaultMaxBatchesPerPass
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Sweeper{
		store: store, gate: gate, cfg: cfg, logger: logger, now: time.Now,
		saved: func(class string) retentionpolicy.Reader { return retentionpolicy.NewReader(store, class) },
	}, nil
}

// Interval is how often a pass starts.
func (s *Sweeper) Interval() time.Duration { return s.cfg.Interval }

const classesSQL = `
SELECT data_class, array_agg(stream ORDER BY stream)
  FROM elitea_runtime.audit_export_dead_letter_classes
 GROUP BY data_class
 ORDER BY data_class`

// platformSQL reads a class's platform row whether or not it was saved.
const platformSQL = `
SELECT min_age_days, max_age_days, allow_project_override
  FROM elitea_runtime.retention_policy
 WHERE scope = 'platform' AND data_class = $1`

// deleteBatchSQL deletes one batch of a class's dead letters older than the
// window that applies to each row ($1 streams, $2 now, $3 platform days or
// NULL for forever, $4 whether project overrides apply, $5 class, $6 the
// override floor, $7 batch size). An override replaces the platform maximum
// for its project's dead letters, raised to the floor and lowered to the
// platform maximum (elitea-main retention.Effective). NULL days keep the row.
const deleteBatchSQL = `
WITH doomed AS (
    SELECT d.id
      FROM elitea_runtime.audit_export_dead_letters AS d
      LEFT JOIN elitea_runtime.retention_policy AS o
             ON $4::boolean AND o.scope = 'project' AND o.data_class = $5::text
            AND o.project_id = d.project_id AND o.max_age_days IS NOT NULL
     WHERE d.stream = ANY($1::text[])
       AND d.dead_lettered_at < $2::timestamptz - make_interval(days => CASE
               WHEN o.id IS NULL THEN $3::int
               ELSE LEAST(GREATEST(o.max_age_days, $6::int), coalesce($3::int, 2147483647))
           END)
     ORDER BY d.dead_lettered_at
     LIMIT $7
       FOR UPDATE OF d SKIP LOCKED
)
DELETE FROM elitea_runtime.audit_export_dead_letters AS victim USING doomed WHERE victim.id = doomed.id`

// window is what a pass applies to one class.
type window struct {
	days      *int // platform maximum; nil keeps forever
	overrides bool // project overrides apply
	floor     int
}

func (w window) deletesNothing() bool { return w.days == nil && !w.overrides }

// Sweep runs one pass.
func (s *Sweeper) Sweep(ctx context.Context) (Stats, error) {
	stats := Stats{Deleted: map[string]int64{}, Drained: true}
	if s.gate(ctx) {
		stats.Suppressed = true
		return stats, nil
	}
	var present bool
	if err := s.store.QueryRow(ctx,
		`SELECT to_regclass('elitea_runtime.audit_export_dead_letter_classes') IS NOT NULL`).Scan(&present); err != nil {
		return stats, fmt.Errorf("dead-letter retention: probe the class table: %w", err)
	}
	if !present {
		return stats, nil // elitea-main below shared 0310: nothing is classed yet
	}
	type classStreams struct {
		class   string
		streams []string
	}
	rows, err := s.store.Query(ctx, classesSQL)
	if err != nil {
		return stats, fmt.Errorf("dead-letter retention: read the classes: %w", err)
	}
	classes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (classStreams, error) {
		var c classStreams
		err := row.Scan(&c.class, &c.streams)
		return c, err
	})
	if err != nil {
		return stats, fmt.Errorf("dead-letter retention: read the classes: %w", err)
	}
	now := s.now().UTC()
	var errs []error
	for _, c := range classes {
		w, err := s.window(ctx, c.class)
		if err != nil {
			// One unreadable policy deletes nothing of its class and does
			// not stop the others.
			errs = append(errs, fmt.Errorf("dead-letter retention: %s policy: %w", c.class, err))
			continue
		}
		if w.deletesNothing() {
			stats.Kept = append(stats.Kept, c.class)
			continue
		}
		drained := false
		for batch := 0; batch < s.cfg.MaxBatchesPerPass; batch++ {
			if err := ctx.Err(); err != nil {
				return stats, errors.Join(append(errs, err)...)
			}
			tag, err := s.store.Exec(ctx, deleteBatchSQL, c.streams, now, w.days, w.overrides, c.class, w.floor, s.cfg.BatchSize)
			if err != nil {
				errs = append(errs, fmt.Errorf("dead-letter retention: delete %s: %w", c.class, err))
				break
			}
			stats.Deleted[c.class] += tag.RowsAffected()
			if tag.RowsAffected() < int64(s.cfg.BatchSize) {
				drained = true
				break
			}
		}
		stats.Drained = stats.Drained && drained
	}
	return stats, errors.Join(errs...)
}

// window resolves a class's maximum the way the class's own sweeper does.
func (s *Sweeper) window(ctx context.Context, class string) (window, error) {
	switch class {
	case classAdminAudit, classSecurityAudit:
		decision, err := s.saved(class)(ctx)
		if err != nil {
			return window{}, err
		}
		if decision.Set {
			return window{days: decision.MaxAgeDays}, nil
		}
		days := s.cfg.SecurityAuditDays
		if class == classAdminAudit {
			days = s.cfg.AdminAuditDays
			if days < s.cfg.AdminAuditFloorDays {
				days = 0 // the audit sweeper refuses this window and keeps every row
			}
		}
		if days <= 0 {
			return window{}, nil
		}
		return window{days: &days}, nil
	}
	var (
		minDays   int
		maxDays   *int
		overrides bool
	)
	err := s.store.QueryRow(ctx, platformSQL, class).Scan(&minDays, &maxDays, &overrides)
	if errors.Is(err, pgx.ErrNoRows) {
		return window{}, nil
	}
	if err != nil {
		return window{}, err
	}
	floor, overridable := overrideFloors[class]
	return window{days: maxDays, overrides: overrides && overridable, floor: max(minDays, floor)}, nil
}

// Pass is the routines.Pass of the sweeper.
func (s *Sweeper) Pass(ctx context.Context) (string, error) {
	timeout := max(s.cfg.Interval/2, time.Minute)
	passCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stats, err := s.Sweep(passCtx)
	if stats.Suppressed {
		s.logger.Info("deadletterretention: maintenance mode is active; not sweeping")
		return routines.OutcomeMaintenance, nil
	}
	var total int64
	for _, n := range stats.Deleted {
		total += n
	}
	if err != nil {
		s.logger.Error("deadletterretention: sweep pass failed", "err", err, "deleted", total)
		return routines.OutcomeError, err
	}
	s.logger.Info("deadletterretention: sweep pass complete",
		"deleted", total, "by_class", stats.Deleted, "kept_forever", stats.Kept, "drained", stats.Drained)
	if !stats.Drained {
		s.logger.Warn("deadletterretention: a class hit the batch ceiling with dead letters still expired",
			"max_batches_per_pass", s.cfg.MaxBatchesPerPass, "batch_size", s.cfg.BatchSize)
	}
	return routines.OutcomeOK, nil
}
