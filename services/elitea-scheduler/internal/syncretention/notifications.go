package syncretention

// Notification retention (ADR-0058 decision 7 "centry.notifications", story
// E11.5b, issue 2712; elitea-main shared 0321).
//
// A sibling of the tombstone sweep, in its package and behind the same
// maintenance gate. One pass does three bounded jobs on
// centry.notifications, each skipping a row an active legal hold covers
// (centry.notification_held: a `project` hold on its project or a `user`
// hold on its person), as the approval ledger's retention does:
//
//  1. Age: deletes SEEN notifications created before now minus the window
//     (NOTIFICATION_RETENTION_DAYS). Unseen ones are kept, however old. A
//     window of 0 keeps seen notifications forever and skips this job only.
//  2. Deferred erasure: deletes the notifications of people whose account
//     is gone (a positive user_id with no public.auth_core__user row; a
//     NULL or non-positive user_id is never treated as a deleted person). The account delete removes
//     them in its own transaction; what is left is what a hold kept, and
//     it goes here once the hold is released.
//  3. Deferred sender removal: removes meta.sender_user_id and meta.sender
//     from notifications that name a person whose account is gone and whom
//     no `user` hold names (centry.notification_user_held).
//
// Each delete writes its sync tombstone through elitea-main's 0144
// trigger, so clients drop the row. Until elitea-main has applied 0321 the
// hold tests do not exist and the pass does nothing (a rolling upgrade).

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
)

// DefaultNotificationRetentionDays is NOTIFICATION_RETENTION_DAYS when it is
// not set.
const DefaultNotificationRetentionDays = 90

// notificationAgeSQL deletes at most $2 seen, unheld notifications created
// before $1, the oldest first.
const notificationAgeSQL = `
	WITH doomed AS (
	    SELECT n.id FROM centry.notifications AS n
	     WHERE n.is_seen
	       AND n.created_at < $1
	       AND NOT centry.notification_held(n.project_id, n.user_id)
	     ORDER BY n.created_at, n.id
	     LIMIT $2
	       FOR UPDATE SKIP LOCKED
	)
	DELETE FROM centry.notifications AS victim USING doomed WHERE victim.id = doomed.id`

// notificationOrphanSQL deletes at most $1 unheld notifications of people
// whose account is gone. Only a row addressed to a real person id (> 0) can
// be an orphan: a NULL or non-positive user_id (a legacy or system row)
// names nobody who was deleted and is never touched. A platform row
// (project NULL, or 0 from an older release) is deleted only on that same
// test: when its positive user id has no account any more.
const notificationOrphanSQL = `
	WITH doomed AS (
	    SELECT n.id FROM centry.notifications AS n
	     WHERE n.user_id IS NOT NULL
	       AND n.user_id > 0
	       AND NOT EXISTS (SELECT 1 FROM public.auth_core__user AS u WHERE u.id = n.user_id)
	       AND NOT centry.notification_held(n.project_id, n.user_id)
	     LIMIT $1
	       FOR UPDATE SKIP LOCKED
	)
	DELETE FROM centry.notifications AS victim USING doomed WHERE victim.id = doomed.id`

// notificationSenderSQL removes, from at most $1 notifications, a sender
// whose account is gone and whom no user hold names.
const notificationSenderSQL = `
	WITH named AS (
	    SELECT n.id
	      FROM centry.notifications AS n
	     CROSS JOIN LATERAL (
	           SELECT CASE WHEN n.meta->>'sender_user_id' ~ '^[0-9]{1,18}$'
	                       THEN (n.meta->>'sender_user_id')::bigint END AS sender) AS s
	     WHERE n.meta ? 'sender_user_id'
	       AND s.sender IS NOT NULL
	       AND s.sender > 0
	       AND NOT EXISTS (SELECT 1 FROM public.auth_core__user AS u WHERE u.id = s.sender)
	       AND NOT centry.notification_user_held(s.sender)
	     LIMIT $1
	       FOR UPDATE OF n SKIP LOCKED
	)
	UPDATE centry.notifications AS target
	   SET meta = target.meta - 'sender_user_id' - 'sender'
	  FROM named WHERE target.id = named.id`

// notificationReadySQL probes the table, the hold tests of 0321 and the
// account table.
const notificationReadySQL = `
	SELECT to_regclass('centry.notifications') IS NOT NULL
	   AND to_regprocedure('centry.notification_held(bigint,bigint)') IS NOT NULL
	   AND to_regprocedure('centry.notification_user_held(bigint)') IS NOT NULL,
	       to_regclass('public.auth_core__user') IS NOT NULL`

// NotificationConfig tunes the notification sweep.
type NotificationConfig struct {
	// RetentionDays is the age of a seen notification that is deleted; 0
	// keeps seen notifications forever (the erasure jobs still run).
	RetentionDays     int
	Interval          time.Duration
	BatchSize         int
	MaxBatchesPerPass int
}

// NotificationStats is one pass's result.
type NotificationStats struct {
	Suppressed bool
	// NotReady: elitea-main has not applied shared 0321 yet.
	NotReady bool
	// Aged, Orphaned and Unnamed count the rows each job changed.
	Aged, Orphaned, Unnamed int64
	// Drained is false when a job hit MaxBatchesPerPass with rows left.
	Drained bool
	// Cutoff is the age cutoff; zero when the age job is off.
	Cutoff time.Time
}

// NotificationSweeper runs the notification retention pass.
type NotificationSweeper struct {
	store  Store
	gate   Gate
	cfg    NotificationConfig
	logger *slog.Logger
	now    func() time.Time
}

// NewNotificationSweeper builds the sweeper. A negative window is refused.
func NewNotificationSweeper(store Store, gate Gate, cfg NotificationConfig, logger *slog.Logger) (*NotificationSweeper, error) {
	if store == nil {
		return nil, errors.New("notification retention needs a store")
	}
	if gate == nil {
		return nil, errors.New("notification retention needs a maintenance gate")
	}
	if cfg.RetentionDays < 0 {
		return nil, errors.New("notification retention days must be 0 (keep forever) or more")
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
	return &NotificationSweeper{store: store, gate: gate, cfg: cfg, logger: logger, now: time.Now}, nil
}

// Interval is the pass interval.
func (s *NotificationSweeper) Interval() time.Duration { return s.cfg.Interval }

// Sweep runs one pass.
func (s *NotificationSweeper) Sweep(ctx context.Context) (NotificationStats, error) {
	stats := NotificationStats{Drained: true}
	if s.gate(ctx) {
		stats.Suppressed = true
		return stats, nil
	}
	var ready, accounts bool
	if err := s.store.QueryRow(ctx, notificationReadySQL).Scan(&ready, &accounts); err != nil {
		return stats, errors.Join(errors.New("syncretention: probe notification retention"), err)
	}
	if !ready {
		stats.NotReady = true
		return stats, nil
	}
	if s.cfg.RetentionDays > 0 {
		stats.Cutoff = s.now().UTC().Add(-time.Duration(s.cfg.RetentionDays) * 24 * time.Hour)
		n, drained, err := s.batches(ctx, "age", notificationAgeSQL, stats.Cutoff)
		stats.Aged, stats.Drained = n, stats.Drained && drained
		if err != nil {
			return stats, err
		}
	}
	if !accounts {
		return stats, nil
	}
	n, drained, err := s.batches(ctx, "deleted people", notificationOrphanSQL)
	stats.Orphaned, stats.Drained = n, stats.Drained && drained
	if err != nil {
		return stats, err
	}
	n, drained, err = s.batches(ctx, "deleted senders", notificationSenderSQL)
	stats.Unnamed, stats.Drained = n, stats.Drained && drained
	return stats, err
}

// batches runs statement until a batch changes fewer rows than the batch
// size or the pass ceiling is reached. The batch size is the last argument.
func (s *NotificationSweeper) batches(ctx context.Context, job, statement string, args ...any) (int64, bool, error) {
	var total int64
	args = append(args, s.cfg.BatchSize)
	for batch := 0; batch < s.cfg.MaxBatchesPerPass; batch++ {
		if err := ctx.Err(); err != nil {
			return total, false, err
		}
		tag, err := s.store.Exec(ctx, statement, args...)
		if err != nil {
			return total, false, errors.Join(errors.New("syncretention: notifications ("+job+")"), err)
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < int64(s.cfg.BatchSize) {
			return total, true, nil
		}
	}
	return total, false, nil
}

// Pass runs one pass and reports its outcome word for the routine registry.
func (s *NotificationSweeper) Pass(ctx context.Context) (string, error) {
	timeout := s.cfg.Interval / 2
	if timeout < time.Minute {
		timeout = time.Minute
	}
	passCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stats, err := s.Sweep(passCtx)
	if err != nil {
		s.logger.Error("syncretention: notification pass failed", "err", err, "window_days", s.cfg.RetentionDays)
		return routines.OutcomeError, err
	}
	if stats.Suppressed {
		s.logger.Info("syncretention: maintenance mode is active; not sweeping notifications")
		return routines.OutcomeMaintenance, nil
	}
	if stats.NotReady {
		s.logger.Info("syncretention: elitea-main has not applied the notification retention migration yet; not sweeping")
		return routines.OutcomeOK, nil
	}
	s.logger.Info("syncretention: notification pass complete", "window_days", s.cfg.RetentionDays,
		"aged", stats.Aged, "deleted_people", stats.Orphaned, "senders_removed", stats.Unnamed, "drained", stats.Drained)
	if !stats.Drained {
		s.logger.Warn("syncretention: a notification job hit the batch ceiling with rows left",
			"max_batches_per_pass", s.cfg.MaxBatchesPerPass, "batch_size", s.cfg.BatchSize)
	}
	return routines.OutcomeOK, nil
}
