// Package securitysignalretention deletes whole expired epochs of the
// security signal ledger (elitea_runtime.security_signals, elitea-main
// shared 0294; ADR-0058 decision 4 "Ledger" and decision 7 "Retention",
// story E0.7a2, issue 2631).
//
// # What it deletes
//
// Each chain partition of the ledger (the platform partition '0' and one
// per project, named by the canonical GUID text of the project) is cut into epochs: elitea-main opens a new epoch on the
// first append after the open one is a week old (platform) or a month old
// (project). This sweeper deletes an epoch only when it is
//
//   - CLOSED: below the partition head's epoch. The open epoch is never
//     deleted, whatever its age. elitea-main closes an idle open epoch that
//     holds a signal once it is past its boundary (the idle rotator of
//     E0.7b, issue 2332), so it becomes deletable here;
//   - EXPIRED: its newest row (the highest partition_seq; recorded_at is set
//     by the database under the head lock) was recorded before now minus the
//     security_signal maximum of the platform retention row;
//   - NOT PINNED by a legal hold (E0.7c, issue 2333): an active project,
//     agent or user hold that covers a row of the epoch keeps it, however
//     old (elitea_runtime.security_signal_epoch_pinned, shared 0308);
//   - the OLDEST stored unpinned epoch of its partition, so a partition is
//     pruned from its start. Only a pinned epoch is ever left behind an
//     epoch that was deleted: the later epoch's signed link is where
//     elitea-main's verifier starts (ADR-0058 decision 4). The epoch right
//     after a pinned one keeps its first row, the signed link that records
//     the pinned epoch's last hash and length, until the pinned epoch is
//     deleted, so the held rows stay checkable to their end.
//
// Epochs are never partly kept: the rows of a chosen epoch go in bounded
// batches until none is left. A batch deletes the NEWEST rows of the epoch
// first, so an interrupted pass leaves a prefix that still verifies from
// partition_seq 1 (and only gets older), and the next pass finishes it.
//
// # Who decides
//
// The ledger's DELETE trigger asks elitea_runtime.security_signal_row_deletable
// for every row (shared 0304 adds the expired-epoch case, shared 0308 the
// legal hold refusal). That function is the authority: the delete statement
// repeats it as a filter, so a policy that was lengthened, or a hold that
// was placed, between two batches stops the deletion with no error, and the
// rest of the epoch stays. This sweeper only picks candidates and
// bounds the work. No database role or GRANT is involved: by default Main,
// the scheduler and the gateway share one DSN, and the trigger is the
// second lock behind this application rule. The scheduler writes nothing to
// the ledger.
//
// # The policy
//
// The security_signal platform row is read whether or not an administrator
// saved it (retentionpolicy.NewPlatformReader): the seeded 400 days is the
// policy. Keep forever (a NULL maximum), a missing row or a missing table
// deletes nothing.
//
// # Replicas
//
// Every batch is its own transaction that first takes a transaction-level
// advisory lock for its partition (pg_try_advisory_xact_lock). A second
// replica that finds the lock taken skips that partition for the pass, so
// two sweepers never delete the same epoch at once and the newest-first
// order holds. No transaction spans two batches.
//
// # Legal holds
//
// Pinning is evaluated on every candidate scan and every batch, never
// cached: a hold placed after an epoch closed pins it, and a released hold
// unpins its epochs for the next pass. The candidate scan walks past pinned
// epochs (counted in Stats.Pinned) to the oldest unpinned one. A hold placed
// while a batch is running takes effect from the next batch: the running
// batch's rows were admitted before the hold existed.
//
// # Not here
//
// The wait for an enabled export sink (E4.9, issue 2396) is export_wait.go.
// The client-key truncation (E7.4, issue 2432) is another
// story. The same routine also deletes deleted projects' partitions
// (project_deletion.go, E0.16a) and completes deferred erasures
// (erasure_pending.go, E0.7d1); see Pass.
package securitysignalretention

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

// MinimumMaxAgeDays is the ADR-0058 floor of the security_signal maximum.
// elitea-main refuses a shorter saved maximum; a shorter value read here
// fails the pass rather than deleting younger signals.
const MinimumMaxAgeDays = 30

// Pass bounds applied when a field is zero.
const (
	DefaultInterval          = time.Hour
	DefaultBatchSize         = 1000
	DefaultMaxBatchesPerPass = 50
	// candidatesPerScan bounds one candidate query (one epoch per partition).
	candidatesPerScan = 100
)

// ledgerPresentSQL tells a database with the ledger (shared 0294) and the
// legal hold pin test (shared 0308) from one without; the statements below
// name them. Without the pin test a pass deletes nothing, so a scheduler
// that runs ahead of the migration can never delete a held epoch.
const ledgerPresentSQL = `SELECT to_regclass('elitea_runtime.security_signals') IS NOT NULL
	AND to_regclass('elitea_runtime.security_signal_heads') IS NOT NULL
	AND to_regprocedure('elitea_runtime.security_signal_epoch_pinned(text, bigint)') IS NOT NULL`

// keptLinkSQL is true when the epoch w.epoch of w.partition, whose newest
// stored row is n, holds nothing but its link while the epoch before it
// still holds a signal (more than a kept link of its own). That link
// records the earlier epoch's last hash and length, so the sweeper keeps it
// as long as that epoch is stored (a legal hold keeps it): elitea-main's
// verifier still checks the held epoch's end against it. It is deleted
// once the earlier epoch is gone.
const keptLinkSQL = `(n.partition_seq = 1 AND n.signal_type = 'chain.epoch_link'
	       AND EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS p
	                    WHERE p.partition = w.partition AND p.epoch = w.epoch - 1
	                      AND NOT (p.partition_seq = 1 AND p.signal_type = 'chain.epoch_link')))`

// newestRowSQL is the lateral read of an epoch's newest stored row.
const newestRowSQL = `(
	           SELECT s.recorded_at, s.partition_seq, s.signal_type FROM elitea_runtime.security_signals AS s
	            WHERE s.partition = w.partition AND s.epoch = w.epoch
	            ORDER BY s.partition_seq DESC
	            LIMIT 1) AS n`

// candidatesSQL lists, per partition, its oldest stored epoch that is closed,
// has its newest row recorded before $1, is not pinned by a legal hold and
// is not a kept link (keptLinkSQL), and the closed, expired epochs it walked
// past because they are pinned (pinned = true). The walk goes from the
// oldest stored epoch to the next one (each step one probe of the
// (partition, epoch, partition_seq) key) while the epoch is closed, expired
// and pinned or a kept link; epochs are recorded in order, so an epoch that
// is not expired ends the walk. Unpinned rows sort first, so pinned ones
// never crowd candidates out of the limit.
const candidatesSQL = `
	WITH RECURSIVE walk AS (
	    SELECT h.partition, h.epoch AS head_epoch, m.epoch
	      FROM elitea_runtime.security_signal_heads AS h
	     CROSS JOIN LATERAL (
	           SELECT s.epoch FROM elitea_runtime.security_signals AS s
	            WHERE s.partition = h.partition
	            ORDER BY s.epoch, s.partition_seq
	            LIMIT 1) AS m
	    UNION ALL
	    SELECT w.partition, w.head_epoch, nx.epoch
	      FROM walk AS w
	     CROSS JOIN LATERAL ` + newestRowSQL + `
	     CROSS JOIN LATERAL (
	           SELECT s.epoch FROM elitea_runtime.security_signals AS s
	            WHERE s.partition = w.partition AND s.epoch > w.epoch
	            ORDER BY s.epoch, s.partition_seq
	            LIMIT 1) AS nx
	     WHERE w.epoch < w.head_epoch
	       AND n.recorded_at < $1
	       AND (elitea_runtime.security_signal_epoch_pinned(w.partition, w.epoch) OR ` + keptLinkSQL + `)
	), steps AS (
	    SELECT w.partition, w.epoch, n.recorded_at,
	           elitea_runtime.security_signal_epoch_pinned(w.partition, w.epoch) AS pinned,
	           ` + keptLinkSQL + ` AS kept_link
	      FROM walk AS w
	     CROSS JOIN LATERAL ` + newestRowSQL + `
	     WHERE w.epoch < w.head_epoch AND n.recorded_at < $1
	)
	SELECT partition, epoch, recorded_at, pinned
	  FROM steps
	 WHERE NOT kept_link
	 ORDER BY pinned, recorded_at, partition, epoch
	 LIMIT $2`

// partitionLockSQL serialises the sweepers of one partition. The key space
// is this package's own (hashtextextended of a prefixed name).
const partitionLockSQL = `SELECT pg_try_advisory_xact_lock(hashtextextended('elitea.security_signal_retention/' || $1::text, 0))`

// notKeptLinkSQL leaves out, of the rows of epoch $2, its link while the
// epoch before it still holds a signal (see keptLinkSQL).
const notKeptLinkSQL = `NOT (partition_seq = 1 AND signal_type = 'chain.epoch_link'
	            AND EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS p
	                         WHERE p.partition = $1 AND p.epoch = $2 - 1
	                           AND NOT (p.partition_seq = 1 AND p.signal_type = 'chain.epoch_link')))`

// deletableSQL asks the trigger's own function before a batch.
// An epoch with no row left (or only a kept link) reads as not deletable or
// empty; the EXISTS tells that apart from a refusal, and the pin test tells
// a hold placed since the candidate scan apart from a policy change.
const deletableSQL = `
	SELECT coalesce(elitea_runtime.security_signal_row_deletable($1, $2), false),
	       EXISTS (SELECT 1 FROM elitea_runtime.security_signals
	                WHERE partition = $1 AND epoch = $2 AND ` + notKeptLinkSQL + `),
	       coalesce(elitea_runtime.security_signal_epoch_pinned($1, $2), false),
	       to_regclass('` + reviewsTable + `') IS NOT NULL`

// deleteBatchSQL deletes at most $3 of the newest rows of one epoch, never
// a kept link. The gate CTE is materialized, so the statement asks
// security_signal_row_deletable once; the DELETE trigger still asks it per
// row (with no active hold that is one probe of legal_holds, otherwise a
// few index probes per active hold), and stays the authority. The reviews
// of the rows go with them through deleteBatchStatement.
const deleteBatchSQL = `
	WITH gate AS MATERIALIZED (
	    SELECT coalesce(elitea_runtime.security_signal_row_deletable($1, $2), false) AS ok
	), doomed AS (
	    SELECT id
	      FROM elitea_runtime.security_signals, gate
	     WHERE gate.ok
	       AND partition = $1 AND epoch = $2
	       AND ` + notKeptLinkSQL + `
	     ORDER BY partition_seq DESC
	     LIMIT $3
	)
	DELETE FROM elitea_runtime.security_signals AS victim
	 USING doomed
	 WHERE victim.id = doomed.id`

// deleteBatchStatement is deleteBatchSQL, with the reviews of the deleted
// rows (E5.5a: their notes may hold personal data, and erasure finds a
// review only through its ledger row) deleted in the same statement when
// withReviews, and recording the export losses when counting.
func deleteBatchStatement(withReviews, counting bool) string {
	statement := deleteBatchSQL
	if withReviews {
		loc := signalBatchTail.FindStringIndex(statement)
		if loc == nil {
			panic("securitysignalretention: deleteBatchSQL does not end in its DELETE")
		}
		i := loc[0]
		statement = statement[:i] + `, reviews AS (
	    DELETE FROM ` + reviewsTable + ` AS r USING doomed WHERE r.signal_id = doomed.id
	)` + statement[i:]
	}
	if counting {
		return countingSignalLosses(statement)
	}
	return statement
}

// Store is the slice of *pgxpool.Pool the sweeper uses.
type Store interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Gate reports whether a maintenance window is active
// (maintenance.(*Switch).Active).
type Gate func(ctx context.Context) bool

// Epoch is one expired, closed epoch of a partition.
type Epoch struct {
	Partition string
	Epoch     int64
	// Newest is the recorded_at of the epoch's newest row; zero when the
	// project-deletion pass asks Config.Hold (any epoch of a deleted project
	// goes, whatever its age).
	Newest time.Time
}

// Hold reports whether an epoch must be kept for now although it expired:
// a seam for further waits next to the export wait of E4.9
// (export_wait.go), which the sweeper applies itself. Nil holds nothing.
type Hold func(ctx context.Context, epoch Epoch) (bool, error)

// Config bounds one pass.
type Config struct {
	Interval          time.Duration
	BatchSize         int
	MaxBatchesPerPass int
	Hold              Hold
	// ExportGrace is how long an expired epoch an enabled export sink has
	// not received is kept (AUDIT_RETENTION_EXPORT_GRACE, chart
	// main.auditExport.expiryGrace; export_wait.go). Zero takes
	// DefaultExportGrace; it is bounded to [MinExportGrace, MaxExportGrace].
	ExportGrace time.Duration
}

// Stats is what one pass did.
type Stats struct {
	// Suppressed: a maintenance window stopped the pass before any work.
	Suppressed bool
	// KeptForever: the policy keeps signals forever (or there is no policy
	// row, or no ledger yet), so nothing was read or deleted.
	KeptForever bool
	MaxAgeDays  int
	Cutoff      time.Time
	// Deleted counts ledger rows removed; Batches the delete transactions.
	Deleted int64
	Batches int
	// Epochs counts epochs whose last rows this pass removed.
	Epochs int
	// Busy counts epochs skipped because another sweeper held the
	// partition; Refused those the delete function no longer admitted (the
	// policy changed); Held those the Hold kept; Pinned the closed, expired
	// epochs a legal hold pins (seen by the candidate scan, or pinned
	// between two batches).
	Busy, Refused, Held, Pinned int
	// Drained: no expired, closed epoch that may be deleted was left. A
	// pinned epoch may not be, so it does not count.
	Drained bool
	// ExportHeld counts epochs an enabled export sink still waits for
	// inside the grace (counted in Held too); Lost the signals deleted past
	// an enabled sink's position, summed over the sinks.
	ExportHeld int
	Lost       int64
}

// Sweeper deletes expired epochs on a timer.
type Sweeper struct {
	store  Store
	gate   Gate
	policy retentionpolicy.Reader
	cfg    Config
	logger *slog.Logger
	now    func() time.Time
}

// New builds the sweeper. The store, the maintenance gate and the policy
// reader are required.
func New(store Store, gate Gate, policy retentionpolicy.Reader, cfg Config, logger *slog.Logger) (*Sweeper, error) {
	switch {
	case store == nil:
		return nil, errors.New("security signal retention needs a store")
	case gate == nil:
		return nil, errors.New("security signal retention needs a maintenance gate")
	case policy == nil:
		return nil, errors.New("security signal retention needs a policy reader")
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
	if cfg.ExportGrace == 0 {
		cfg.ExportGrace = DefaultExportGrace
	}
	if cfg.ExportGrace < MinExportGrace || cfg.ExportGrace > MaxExportGrace {
		return nil, fmt.Errorf("security signal retention: export grace %s is outside %s to %s", cfg.ExportGrace, MinExportGrace, MaxExportGrace)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Sweeper{store: store, gate: gate, policy: policy, cfg: cfg, logger: logger, now: time.Now}, nil
}

// Interval is the pass interval.
func (s *Sweeper) Interval() time.Duration { return s.cfg.Interval }

// Pass runs one pass for the routine registry loop: the retention of
// expired epochs (Sweep), then the deletion of deleted projects' partitions
// (SweepProjects, project_deletion.go) and the completion of deferred
// erasures (SweepErasurePending, erasure_pending.go). Each runs whatever
// the others did: a keep-forever policy, or a retention failure, never
// stops the other two.
func (s *Sweeper) Pass(ctx context.Context) (string, error) {
	passCtx, cancel := context.WithTimeout(ctx, max(s.cfg.Interval/2, time.Minute))
	defer cancel()
	if s.gate(passCtx) {
		s.logger.Info("securitysignalretention: maintenance mode is active; not sweeping")
		return routines.OutcomeMaintenance, nil
	}
	retentionErr := s.passRetention(passCtx)
	projects, projectErr := s.SweepProjects(passCtx)
	if projectErr != nil {
		s.logger.Error("securitysignalretention: project deletion pass failed",
			"err", projectErr, "failed_partitions", projects.Failed, "rows_deleted", projects.Rows,
			"partitions", projects.Partitions)
	} else if !projects.Suppressed && !projects.Absent {
		s.logger.Info("securitysignalretention: project deletion pass complete",
			"partitions", projects.Partitions, "rows", projects.Rows, "windows", projects.Windows,
			"counters", projects.Counters, "heads", projects.Heads, "batches", projects.Batches,
			"pinned", projects.Pinned, "held", projects.Held, "busy", projects.Busy,
			"export_held", projects.ExportHeld, "lost_to_export", projects.Lost)
	}
	erasure, erasureErr := s.SweepErasurePending(passCtx)
	if erasureErr != nil {
		s.logger.Error("securitysignalretention: erasure completion pass failed",
			"err", erasureErr, "failed", erasure.Failed, "erased", erasure.Erased)
	} else if !erasure.Suppressed && !erasure.Absent && erasure.Erased > 0 {
		s.logger.Info("securitysignalretention: erasure completion pass complete",
			"erased", erasure.Erased, "client_keys", erasure.ClientKeys, "notes", erasure.Notes)
	}
	if err := errors.Join(retentionErr, projectErr, erasureErr); err != nil {
		return routines.OutcomeError, err
	}
	return routines.OutcomeOK, nil
}

// passRetention runs Sweep and logs it.
func (s *Sweeper) passRetention(ctx context.Context) error {
	stats, err := s.Sweep(ctx)
	if err != nil {
		s.logger.Error("securitysignalretention: sweep pass failed",
			"err", err, "max_age_days", stats.MaxAgeDays, "deleted_before_failure", stats.Deleted)
		return err
	}
	if stats.Suppressed {
		return nil
	}
	if stats.KeptForever {
		s.logger.Info("securitysignalretention: security signals are kept forever (policy, or no ledger yet); not deleting expired epochs")
		return nil
	}
	s.logger.Info("securitysignalretention: sweep pass complete",
		"max_age_days", stats.MaxAgeDays,
		"cutoff", stats.Cutoff.Format(time.RFC3339),
		"deleted", stats.Deleted,
		"epochs", stats.Epochs,
		"batches", stats.Batches,
		"busy", stats.Busy,
		"refused", stats.Refused,
		"held", stats.Held,
		"pinned", stats.Pinned,
		"export_held", stats.ExportHeld,
		"lost_to_export", stats.Lost,
		"drained", stats.Drained)
	if stats.Lost > 0 {
		s.logger.Warn("securitysignalretention: expired signals an enabled export sink had not received were deleted after the export grace",
			"signals_lost_summed_over_sinks", stats.Lost, "grace", s.cfg.ExportGrace.String())
	}
	return nil
}

// Sweep runs one pass and reports what it did. Exported so a test drives a
// pass with its own clock instead of a ticker.
func (s *Sweeper) Sweep(ctx context.Context) (Stats, error) {
	stats := Stats{}
	if s.gate(ctx) {
		stats.Suppressed = true
		return stats, nil
	}
	decision, err := s.policy(ctx)
	if err != nil {
		// A destructive pass with an unknown policy deletes nothing.
		return stats, err
	}
	if !decision.Set || decision.MaxAgeDays == nil {
		stats.KeptForever = true
		return stats, nil
	}
	days := *decision.MaxAgeDays
	if days < MinimumMaxAgeDays {
		return stats, fmt.Errorf("security_signal maximum of %d days is below the %d-day floor; nothing deleted", days, MinimumMaxAgeDays)
	}
	stats.MaxAgeDays = days
	stats.Cutoff = s.now().UTC().Add(-time.Duration(days) * 24 * time.Hour)

	var present bool
	if err := s.store.QueryRow(ctx, ledgerPresentSQL).Scan(&present); err != nil {
		return stats, fmt.Errorf("check the security signal ledger: %w", err)
	}
	if !present {
		stats.KeptForever = true
		return stats, nil
	}

	wait, err := s.exportWaitPresent(ctx)
	if err != nil {
		return stats, err
	}
	maxAge := time.Duration(days) * 24 * time.Hour
	// skip holds the epochs this pass will not retry: busy, refused or held.
	skip := map[Epoch]bool{}
	for stats.Batches < s.cfg.MaxBatchesPerPass {
		candidates, err := s.candidates(ctx, stats.Cutoff)
		if err != nil {
			return stats, err
		}
		progressed := false
		for _, c := range candidates {
			epoch := c.Epoch
			if skip[epoch] {
				continue
			}
			if c.Pinned {
				stats.Pinned++
				skip[epoch] = true
				continue
			}
			if s.cfg.Hold != nil {
				held, err := s.cfg.Hold(ctx, epoch)
				if err != nil {
					return stats, fmt.Errorf("read the hold of partition %s epoch %d: %w", epoch.Partition, epoch.Epoch, err)
				}
				if held {
					stats.Held++
					skip[epoch] = true
					continue
				}
			}
			if wait {
				// The epoch expired when its newest row passed the maximum.
				held, err := s.exportHeld(ctx, epoch, epoch.Newest.Add(maxAge))
				if err != nil {
					return stats, err
				}
				if held {
					stats.Held++
					stats.ExportHeld++
					skip[epoch] = true
					continue
				}
			}
			outcome, err := s.deleteEpoch(ctx, epoch, wait, &stats)
			if err != nil {
				return stats, err
			}
			switch outcome {
			case epochGone:
				stats.Epochs++
				progressed = true
			case epochEmpty:
				// Another sweeper finished it after the candidate scan.
				progressed = true
			case epochBusy:
				stats.Busy++
				skip[epoch] = true
			case epochRefused:
				stats.Refused++
				skip[epoch] = true
			case epochPinned:
				stats.Pinned++
				skip[epoch] = true
			case epochBudget:
				return stats, nil
			}
		}
		if !progressed {
			// Nothing left that this pass may delete. Drained only when no
			// candidate was skipped either; a pinned epoch may not be
			// deleted, so it does not count.
			stats.Drained = stats.Busy == 0 && stats.Refused == 0 && stats.Held == 0
			return stats, nil
		}
	}
	return stats, nil
}

// candidate is one row of candidatesSQL.
type candidate struct {
	Epoch
	// Pinned: a legal hold pins the epoch; it is reported, not deleted.
	Pinned bool
}

func (s *Sweeper) candidates(ctx context.Context, cutoff time.Time) ([]candidate, error) {
	rows, err := s.store.Query(ctx, candidatesSQL, cutoff, candidatesPerScan)
	if err != nil {
		return nil, fmt.Errorf("list expired security signal epochs: %w", err)
	}
	defer rows.Close()
	var out []candidate
	for rows.Next() {
		var e candidate
		if err := rows.Scan(&e.Partition, &e.Epoch.Epoch, &e.Newest, &e.Pinned); err != nil {
			return nil, fmt.Errorf("list expired security signal epochs: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list expired security signal epochs: %w", err)
	}
	return out, nil
}

type epochOutcome int

const (
	// epochGone: this call deleted the epoch's last rows.
	epochGone epochOutcome = iota
	// epochEmpty: the epoch had no row left when the batch looked.
	epochEmpty
	epochBusy
	epochRefused
	// epochPinned: a legal hold pins the epoch (placed since the scan).
	epochPinned
	epochBudget
)

// deleteEpoch removes the rows of one epoch in batches until none is left,
// another sweeper holds the partition, the function refuses or the pass's
// batch budget is spent.
func (s *Sweeper) deleteEpoch(ctx context.Context, epoch Epoch, counting bool, stats *Stats) (epochOutcome, error) {
	deletedHere := false
	for {
		if stats.Batches >= s.cfg.MaxBatchesPerPass {
			return epochBudget, nil
		}
		if err := ctx.Err(); err != nil {
			return epochBudget, err
		}
		removed, lost, outcome, err := s.deleteBatch(ctx, epoch, counting)
		if err != nil {
			return epochBudget, err
		}
		switch outcome {
		case epochEmpty:
			// Nothing left: no batch is counted. The epoch is this call's
			// when an earlier batch here removed rows (an exact multiple
			// of BatchSize).
			if deletedHere {
				return epochGone, nil
			}
			return epochEmpty, nil
		case epochBusy:
			return epochBusy, nil
		case epochRefused, epochPinned:
			// Not admitted (any more): the policy changed or a hold was
			// placed, possibly between two batches of this epoch. The rest
			// stays, a verifiable prefix.
			return outcome, nil
		}
		stats.Batches++
		stats.Deleted += removed
		stats.Lost += lost
		deletedHere = deletedHere || removed > 0
		if removed < int64(s.cfg.BatchSize) {
			if !deletedHere {
				return epochEmpty, nil
			}
			return epochGone, nil
		}
	}
}

// deleteBatch is one transaction: the partition lock, the function's answer
// and at most BatchSize of the epoch's newest rows, with the export losses
// when counting (export_wait.go).
func (s *Sweeper) deleteBatch(ctx context.Context, epoch Epoch, counting bool) (removed, lost int64, outcome epochOutcome, err error) {
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return 0, 0, epochBudget, fmt.Errorf("begin a security signal retention batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked bool
	if err := tx.QueryRow(ctx, partitionLockSQL, epoch.Partition).Scan(&locked); err != nil {
		return 0, 0, epochBudget, fmt.Errorf("lock security signal partition %s: %w", epoch.Partition, err)
	}
	if !locked {
		return 0, 0, epochBusy, nil
	}
	var deletable, stored, pinned, reviews bool
	if err := tx.QueryRow(ctx, deletableSQL, epoch.Partition, epoch.Epoch).Scan(&deletable, &stored, &pinned, &reviews); err != nil {
		return 0, 0, epochBudget, fmt.Errorf("ask whether partition %s epoch %d is deletable: %w", epoch.Partition, epoch.Epoch, err)
	}
	switch {
	case !stored:
		return 0, 0, epochEmpty, nil
	case !deletable && pinned:
		return 0, 0, epochPinned, nil
	case !deletable:
		return 0, 0, epochRefused, nil
	}
	if counting {
		err = tx.QueryRow(ctx, deleteBatchStatement(reviews, true), epoch.Partition, epoch.Epoch, s.cfg.BatchSize).Scan(&removed, &lost)
	} else {
		var tag pgconn.CommandTag
		tag, err = tx.Exec(ctx, deleteBatchStatement(reviews, false), epoch.Partition, epoch.Epoch, s.cfg.BatchSize)
		removed = tag.RowsAffected()
	}
	if err != nil {
		return 0, 0, epochBudget, fmt.Errorf("delete from partition %s epoch %d: %w", epoch.Partition, epoch.Epoch, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, epochBudget, fmt.Errorf("commit partition %s epoch %d: %w", epoch.Partition, epoch.Epoch, err)
	}
	return removed, lost, epochGone, nil
}
