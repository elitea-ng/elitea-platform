package projectbackup

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Runner takes the queued jobs, one at a time per replica, and runs them. A job
// whose lease ran out (a replica was killed) is taken again; a backup starts
// from the beginning and a restore starts again from its archive, and neither
// leaves a half result because the archive is written last and the definitions
// are one transaction.
type Runner struct {
	Service *Service
	Sink    Sink
	Logger  *slog.Logger
	// Every is the pause between looks at the queue.
	Every time.Duration
	// MayStart is false in a self-check: no background work then.
	MayStart func() bool
}

// Run works until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	if r.Every <= 0 {
		r.Every = 5 * time.Second
	}
	logger := r.Logger
	if logger == nil {
		logger = slog.Default()
	}
	tick := time.NewTicker(r.Every)
	defer tick.Stop()
	sweep := time.NewTicker(time.Minute)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweep.C:
			r.sweep(ctx, logger)
		case <-tick.C:
			if r.MayStart != nil && !r.MayStart() {
				continue
			}
			job, ok, err := r.Service.Store.Claim(ctx, r.Service.Owner, LeaseFor)
			if err != nil {
				logger.WarnContext(ctx, "project backup: claim failed", "error", err)
				continue
			}
			if ok {
				r.work(ctx, logger, job)
			}
		}
	}
}

func (r *Runner) work(ctx context.Context, logger *slog.Logger, job Job) {
	jobCtx, stop := context.WithCancel(ctx)
	defer stop()
	var mu sync.Mutex
	done, total := 0, 0
	canceled := false
	lost := false
	beat := func() {
		mu.Lock()
		d, t := done, total
		mu.Unlock()
		owned, cancel, err := r.Service.Store.Heartbeat(jobCtx, job.ID, r.Service.Owner, LeaseFor, d, t)
		mu.Lock()
		defer mu.Unlock()
		if err == nil && !owned {
			lost = true
			stop()
		}
		if cancel {
			canceled = true
		}
	}
	finished := make(chan struct{})
	go func() {
		t := time.NewTicker(HeartbeatEvery)
		defer t.Stop()
		for {
			select {
			case <-finished:
				return
			case <-jobCtx.Done():
				return
			case <-t.C:
				beat()
			}
		}
	}()
	check := func(d, t int) (bool, error) {
		mu.Lock()
		done, total = d, t
		c := canceled
		mu.Unlock()
		if !c {
			beat()
			mu.Lock()
			c = canceled
			mu.Unlock()
		}
		return c, nil
	}
	var err error
	switch job.Kind {
	case KindBackup:
		err = r.Service.RunBackup(jobCtx, job, check)
	case KindRestore:
		err = r.runRestore(jobCtx, job, check)
	}
	close(finished)
	mu.Lock()
	wasLost := lost
	mu.Unlock()
	if err != nil && !wasLost {
		// The reason is on the job already; the log keeps the class only.
		logger.WarnContext(ctx, "project backup: job ended", "job", job.ID, "kind", job.Kind, "outcome", "failed")
	}
}

func (r *Runner) runRestore(ctx context.Context, job Job, check func(int, int) (bool, error)) error {
	if job.ArchiveID == nil {
		_ = r.Service.Store.Finish(ctx, job.ID, r.Service.Owner, StateFailed, "preview_not_found", "", map[string]any{})
		return ErrUnreadable
	}
	archive, err := r.Service.Store.Archive(ctx, job.Project, *job.ArchiveID)
	if err != nil {
		_ = r.Service.Store.Finish(ctx, job.ID, r.Service.Owner, StateFailed, "preview_not_found", "", map[string]any{})
		return err
	}
	return r.Service.RunRestore(ctx, r.Sink, job, archive, check)
}

// sweep removes the bytes of expired archives and any sealed key that outlived
// its job.
func (r *Runner) sweep(ctx context.Context, logger *slog.Logger) {
	if r.MayStart != nil && !r.MayStart() {
		return
	}
	if _, err := r.Service.Store.DropSealedKeys(ctx); err != nil {
		logger.WarnContext(ctx, "project backup: drop sealed keys failed", "error", err)
	}
	expired, err := r.Service.Store.Expired(ctx, 50)
	if err != nil {
		logger.WarnContext(ctx, "project backup: expiry failed", "error", err)
		return
	}
	for _, archive := range expired {
		// The key comes from the id, so a row that never learned its key still
		// has its bytes removed.
		if err := r.Service.Blobs.Delete(ctx, archive.Project, ObjectKeyFor(archive.ID)); err != nil {
			logger.WarnContext(ctx, "project backup: delete expired bytes failed", "archive", archive.ID)
		}
	}
	// A project that a restore into a new project made, and that nothing was
	// applied to, is removed whatever way the job ended (failed, cancelled,
	// expired).
	if r.Sink != nil {
		targets, err := r.Service.Store.AbandonedTargets(ctx, 20)
		if err != nil {
			logger.WarnContext(ctx, "project backup: list abandoned projects failed", "error", err)
		}
		for _, target := range targets {
			if id, ok := objectids.Param[objectids.ProjectID](target.Project); ok {
				if err := r.Sink.RemoveProject(ctx, id); err != nil {
					logger.WarnContext(ctx, "project backup: remove abandoned project failed", "job", target.Job)
				}
			}
		}
	}
	// A restore into an existing project that died, or ended without applying,
	// may have written credentials before its objects. They are removed here, and
	// the ledger is cleared only when everything is gone, so a failure is tried
	// again at the next sweep.
	if r.Service.Credentials != nil {
		r.Service.CleanAbandonedCredentials(ctx, logger)
	}
	if _, err := r.Service.Store.DeleteOldRows(ctx); err != nil {
		logger.WarnContext(ctx, "project backup: delete old rows failed", "error", err)
	}
}
