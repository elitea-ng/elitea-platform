package syncretention

// Notification retention (ADR-0058 decision 7 "centry.notifications", story
// E11.5b, issue 2712; elitea-main shared 0325).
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
//     is gone (a user_id with no public.auth_core__user row; a
//     NULL or nil user_id is never treated as a deleted person). The account delete removes
//     them in its own transaction; what is left is what a hold kept, and
//     it goes here once the hold is released.
//  3. Deferred sender removal: removes meta.sender_user_id and meta.sender
//     from notifications that name a person whose account is gone and whom
//     no `user` hold names.
//
// Each delete writes its sync tombstone through elitea-main's 0144
// trigger, so clients drop the row. Until elitea-main has applied 0325 the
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

// notificationAgeSQL deletes at most $4 seen, unheld notifications created
// before $1 and after the keyset cursor ($2, $3), the oldest first, and
// returns how many it deleted and the last (created_at, seq) it deleted. The
// sweeper carries the cursor from batch to batch, so held rows the first
// batch stepped over are not read again by every later batch of the pass.
const notificationAgeSQL = `
	WITH doomed AS (
	    SELECT n.id FROM centry.notifications AS n
	     WHERE n.is_seen
	       AND n.created_at < $1
	       AND (n.created_at, n.seq) > ($2::timestamptz, $3::bigint)
	       AND NOT (centry.notification_held(n.project_id, NULL::bigint) OR EXISTS (
	           SELECT 1 FROM elitea_runtime.legal_holds AS lh
	            WHERE lh.scope = 'user' AND lh.user_guid = n.user_id AND lh.released_at IS NULL))
	     ORDER BY n.created_at, n.seq
	     LIMIT $4
	       FOR UPDATE SKIP LOCKED
	), gone AS (
	    DELETE FROM centry.notifications AS victim USING doomed
	     WHERE victim.id = doomed.id
	    RETURNING victim.created_at, victim.seq
	)
	SELECT count(*),
	       (array_agg(created_at ORDER BY created_at DESC, seq DESC))[1],
	       (array_agg(seq ORDER BY created_at DESC, seq DESC))[1]
	  FROM gone`

// notificationOrphanSQL deletes at most $1 unheld notifications of people
// whose account is gone. Only a row addressed to a person can be an orphan:
// a NULL or nil user_id (a system row)
// names nobody who was deleted and is never touched. A platform row
// (project NULL, or 0 from an older release) is deleted only on that same
// test: when its user id has no account any more.
//
// The gone ids are found first, by stepping through the distinct user ids
// on 0144's (user_id, sync_at, id) index (one index probe per person, not a
// read of every row), and only their rows meet the per-row hold test.
const notificationOrphanSQL = `
	WITH RECURSIVE addressed(uid) AS (
	    (SELECT n.user_id FROM centry.notifications AS n WHERE n.user_id > '00000000-0000-0000-0000-000000000000'::uuid ORDER BY n.user_id LIMIT 1)
	    UNION ALL
	    SELECT (SELECT n.user_id FROM centry.notifications AS n WHERE n.user_id > a.uid ORDER BY n.user_id LIMIT 1)
	      FROM addressed AS a WHERE a.uid IS NOT NULL
	), gone AS (
	    SELECT a.uid FROM addressed AS a
	     WHERE a.uid IS NOT NULL
	       AND NOT EXISTS (SELECT 1 FROM public.auth_core__user AS u WHERE u.id = a.uid)
	), doomed AS (
	    SELECT n.id FROM centry.notifications AS n
	      JOIN gone ON n.user_id = gone.uid
	     WHERE NOT (centry.notification_held(n.project_id, NULL::bigint) OR EXISTS (
	           SELECT 1 FROM elitea_runtime.legal_holds AS lh
	            WHERE lh.scope = 'user' AND lh.user_guid = n.user_id AND lh.released_at IS NULL))
	     LIMIT $1
	       FOR UPDATE OF n SKIP LOCKED
	)
	DELETE FROM centry.notifications AS victim USING doomed WHERE victim.id = doomed.id`

// notificationSenderSQL removes, from at most $1 notifications, a sender
// whose account is gone and whom no user hold names. Like the orphan job it
// finds the gone senders first, stepping through the distinct sender values
// on 0325's notifications_sender_idx, and tests each sender's hold once.
//
// The UPDATE fires 0144's stamp trigger, which moves sync_at: clients sync
// on sync_at, so one that holds the notification is served the copy
// without the sender.
const notificationSenderSQL = `
	WITH RECURSIVE named(sender) AS (
	    SELECT (SELECT min(n.meta->>'sender_user_id') FROM centry.notifications AS n
	             WHERE n.meta ? 'sender_user_id')
	    UNION ALL
	    SELECT (SELECT min(n.meta->>'sender_user_id') FROM centry.notifications AS n
	             WHERE n.meta ? 'sender_user_id' AND n.meta->>'sender_user_id' > s.sender)
	      FROM named AS s WHERE s.sender IS NOT NULL
	), gone AS (
	    SELECT s.sender
	      FROM named AS s
	     CROSS JOIN LATERAL (
	           SELECT CASE WHEN s.sender ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN s.sender::uuid END AS id) AS person
	     WHERE person.id IS NOT NULL
	       AND person.id <> '00000000-0000-0000-0000-000000000000'::uuid
	       AND NOT EXISTS (SELECT 1 FROM public.auth_core__user AS u WHERE u.id = person.id)
	       AND NOT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds AS lh
	                        WHERE lh.scope = 'user' AND lh.user_guid = person.id AND lh.released_at IS NULL)
	), doomed AS (
	    SELECT n.id FROM centry.notifications AS n
	      JOIN gone ON n.meta ? 'sender_user_id' AND n.meta->>'sender_user_id' = gone.sender
	     LIMIT $1
	       FOR UPDATE OF n SKIP LOCKED
	)
	UPDATE centry.notifications AS target
	   SET meta = target.meta - 'sender_user_id' - 'sender'
	  FROM doomed WHERE target.id = doomed.id`

// notificationReadySQL probes the table, the hold test, the holds table and the
// account table.
const notificationReadySQL = `
	SELECT to_regclass('centry.notifications') IS NOT NULL
	   AND to_regprocedure('centry.notification_held(uuid,bigint)') IS NOT NULL
	   AND to_regclass('elitea_runtime.legal_holds') IS NOT NULL,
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
	// NotReady: elitea-main has not applied shared 0325 yet.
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
		n, drained, err := s.ageBatches(ctx, stats.Cutoff)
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

// ageBatches runs notificationAgeSQL like batches, carrying the keyset
// cursor from one batch to the next.
func (s *NotificationSweeper) ageBatches(ctx context.Context, cutoff time.Time) (int64, bool, error) {
	var total int64
	afterAt, afterSeq := time.Time{}, int64(0)
	for batch := 0; batch < s.cfg.MaxBatchesPerPass; batch++ {
		if err := ctx.Err(); err != nil {
			return total, false, err
		}
		var (
			deleted int64
			lastAt  *time.Time
			lastSeq *int64
		)
		if err := s.store.QueryRow(ctx, notificationAgeSQL, cutoff, afterAt, afterSeq, s.cfg.BatchSize).
			Scan(&deleted, &lastAt, &lastSeq); err != nil {
			return total, false, errors.Join(errors.New("syncretention: notifications (age)"), err)
		}
		total += deleted
		if deleted < int64(s.cfg.BatchSize) || lastAt == nil || lastSeq == nil {
			return total, true, nil
		}
		afterAt, afterSeq = *lastAt, *lastSeq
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
