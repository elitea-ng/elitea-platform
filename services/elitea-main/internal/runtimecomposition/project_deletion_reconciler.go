package runtimecomposition

// The project-deletion reconciler (#1211).
//
// A project delete removes the project row in one transaction and records what
// is left to clean up in the cleanup journal (centry.project_deletions). It then
// runs the cleanup steps itself; a step can fail, the process can die. The
// journal row stays incomplete, and this loop finishes it: it claims incomplete
// rows older than a grace period and past their backoff, and resumes their
// remaining steps.
//
// The journal row is the single source of truth. A pass claims ONE row at a
// time: the claim is a short FOR UPDATE SKIP LOCKED transaction that stamps a
// lease on that row (projectprovisioning.ClaimNextDeletion), the row is worked,
// and only then is the next claimed. No row is leased while it waits in a local
// queue, so a slow row never ties up its neighbours, concurrent replicas never
// work the same row, and no lock or connection is held while the steps run. The
// backoff is stored in the row (attempts, next_attempt_at), not in memory, so a
// restart or another replica keeps it.
//
// Shape (the same as index_manual_stop_cleanup_reconciler.go): a bounded batch
// per pass and a jittered interval so replicas do not tick in step.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
)

const (
	// DefaultProjectDeletionGracePeriod is how old a journal row must be before
	// the reconciler touches it, so it never competes with the delete that
	// wrote it and is still running its cleanup (that delete also holds the
	// row's lease).
	DefaultProjectDeletionGracePeriod = 5 * time.Minute
	// DefaultProjectDeletionInterval is the pause between passes.
	DefaultProjectDeletionInterval = time.Minute
	// DefaultProjectDeletionBatch bounds the journal rows one pass claims.
	DefaultProjectDeletionBatch = 5
)

// ProjectDeletionJournal is the cleanup journal the reconciler drains.
// *projectprovisioning.Provisioner implements it.
type ProjectDeletionJournal interface {
	ClaimNextDeletion(ctx context.Context, grace time.Duration) (projectID objectids.ProjectID, ok bool, err error)
	// ResumeDeletion reports completed only when the journal row ended complete.
	ResumeDeletion(ctx context.Context, projectID objectids.ProjectID) (completed bool, err error)
}

// ProjectDeletionReconcilerConfig tunes the loop. Zero fields take the defaults.
type ProjectDeletionReconcilerConfig struct {
	GracePeriod time.Duration
	Interval    time.Duration
	BatchSize   int
}

// ProjectDeletionReconciler finishes project deletes whose cleanup did not
// complete. Build it with NewProjectDeletionReconciler and run it with Run.
type ProjectDeletionReconciler struct {
	journal ProjectDeletionJournal
	config  ProjectDeletionReconcilerConfig
	logger  *slog.Logger

	wait func(context.Context, time.Duration) error

	finished atomic.Int64
	failed   atomic.Int64
	errored  atomic.Int64
}

// NewProjectDeletionReconciler validates its collaborators and fills the
// configuration defaults.
func NewProjectDeletionReconciler(
	journal ProjectDeletionJournal,
	config ProjectDeletionReconcilerConfig,
	logger *slog.Logger,
) (*ProjectDeletionReconciler, error) {
	if journal == nil {
		return nil, errors.New("project deletion reconciler: the deletion journal is required")
	}
	if config.GracePeriod < 0 || config.Interval < 0 || config.BatchSize < 0 {
		return nil, errors.New("project deletion reconciler: configuration is invalid")
	}
	if config.GracePeriod == 0 {
		config.GracePeriod = DefaultProjectDeletionGracePeriod
	}
	if config.Interval == 0 {
		config.Interval = DefaultProjectDeletionInterval
	}
	if config.BatchSize == 0 {
		config.BatchSize = DefaultProjectDeletionBatch
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &ProjectDeletionReconciler{
		journal: journal,
		config:  config,
		logger:  logger,
		wait:    waitCurrentIndexMetaTerminalReconciler,
	}, nil
}

// Finished is the number of journal rows the reconciler has completed.
func (r *ProjectDeletionReconciler) Finished() int64 { return r.finished.Load() }

// Failed is the number of resumed cleanups that left a step undone (the row
// backs off and is retried).
func (r *ProjectDeletionReconciler) Failed() int64 { return r.failed.Load() }

// Errors is the number of passes that could not claim rows at all.
func (r *ProjectDeletionReconciler) Errors() int64 { return r.errored.Load() }

// workspaceOrphanReconciler is what a journal that also finishes the workspace
// store of projects an older replica deleted offers (projectprovisioning).
type workspaceOrphanReconciler interface {
	ReconcileWorkspaceOrphans(ctx context.Context, limit int) (int, error)
}

// keyShredFinisher is what a journal that also finishes the destructions of
// project keys offers (projectprovisioning).
type keyShredFinisher interface {
	FinishKeyShreds(ctx context.Context) (int, error)
}

// finishKeyShreds marks the destructions of keys whose settle time is over as
// finished. It is cheap, and it runs on every pass, also when no journal row is
// open: a destruction is recorded as finished long after its journal row is
// complete.
func (r *ProjectDeletionReconciler) finishKeyShreds(ctx context.Context) {
	finisher, ok := r.journal.(keyShredFinisher)
	if !ok {
		return
	}
	finished, err := finisher.FinishKeyShreds(ctx)
	if err != nil {
		r.logger.ErrorContext(ctx, "the destruction of project keys could not be marked finished; the next pass retries", "err", err)
		return
	}
	if finished > 0 {
		r.logger.InfoContext(ctx, "the destruction of project keys is finished: no process holds them any more", "destructions", finished)
	}
}

func (r *ProjectDeletionReconciler) reconcileWorkspaceOrphans(ctx context.Context) int {
	orphans, ok := r.journal.(workspaceOrphanReconciler)
	if !ok {
		return 0
	}
	finished, err := orphans.ReconcileWorkspaceOrphans(ctx, r.config.BatchSize)
	if err != nil {
		r.logger.ErrorContext(ctx, "the workspace store of a deleted project could not be purged; the next pass retries", "err", err)
	}
	return finished
}

// RunOnce works up to one batch of stale journal rows, claiming and resuming
// them one at a time. It returns how many rows it worked. A failed cleanup is
// logged and counted; the journal row records its own backoff. The error is
// non-nil only when a claim itself failed or ctx ended.
func (r *ProjectDeletionReconciler) RunOnce(ctx context.Context) (int, error) {
	defer r.finishKeyShreds(ctx)
	worked := 0
	for worked < r.config.BatchSize {
		if err := ctx.Err(); err != nil {
			return worked, err
		}
		id, ok, err := r.journal.ClaimNextDeletion(ctx, r.config.GracePeriod)
		if err != nil {
			return worked, err
		}
		if !ok {
			return worked + r.reconcileWorkspaceOrphans(ctx), nil
		}
		worked++
		completed, err := r.journal.ResumeDeletion(ctx, id)
		switch {
		case err == nil && completed:
			r.finished.Add(1)
			r.logger.InfoContext(ctx, "finished the cleanup of a deleted project", "project_id", id)
		case errors.Is(err, projectprovisioning.ErrProjectNotFound):
			// The journal row vanished between the claim and the read: there is
			// nothing left to finish, and nothing was finished by this pass.
			r.logger.WarnContext(ctx, "a claimed project deletion has no journal row", "project_id", id)
		case err == nil && ctx.Err() != nil:
			// Not completed, and the process is stopping: the run released its
			// lease without counting an attempt. The row stays open; nothing is
			// counted.
			r.logger.InfoContext(ctx, "the cleanup of a deleted project was interrupted; the journal keeps it open", "project_id", id)
		default:
			// A step failed, or one failed quietly (retried, not reported): the
			// row is open and backs off. Either way it is not finished.
			r.failed.Add(1)
			r.logger.ErrorContext(ctx, "the cleanup of a deleted project did not finish; the journal retries it after its backoff",
				"project_id", id, "failed_total", r.failed.Load(), "err", err)
		}
	}
	return worked, nil
}

// Run loops until ctx is cancelled. The interval is jittered by up to +-20% so
// replicas do not run their passes in step.
func (r *ProjectDeletionReconciler) Run(ctx context.Context) error {
	if r == nil || r.journal == nil || ctx == nil {
		return errors.New("project deletion reconciler is incomplete")
	}
	return runReconcilerPasses(ctx, r.config.Interval, r.wait, r.RunOnce, func(err error) {
		r.errored.Add(1)
		r.logger.ErrorContext(ctx, "project deletion reconciliation failed", "err", err)
	})
}

// runReconcilerPasses is the pass loop the two cleanup-journal reconcilers
// share (this one and ToolkitDeletionReconciler): runOnce, then wait the
// interval jittered by up to +-20% so replicas do not run their passes in step,
// until ctx ends. A pass that fails for a reason other than ctx ending is
// reported to onError and the loop goes on; ctx's end is returned.
func runReconcilerPasses(
	ctx context.Context,
	interval time.Duration,
	wait func(context.Context, time.Duration) error,
	runOnce func(context.Context) (int, error),
	onError func(error),
) error {
	for {
		if _, err := runOnce(ctx); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			onError(err)
		}
		jitter := 0.8 + 0.4*rand.Float64()
		if err := wait(ctx, time.Duration(float64(interval)*jitter)); err != nil {
			return err
		}
	}
}

var _ publisherRunner = (*ProjectDeletionReconciler)(nil)
