package runtimecomposition

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// The abandoned run settler (#4419).
//
// A worker that gives up on the terminal output of a run (the log code
// agent_delivery.terminal_abandoned) leaves the run CLAIMED or RUNNING, its
// answer streaming and its slot taken. Main's own sweep is the guarantee that
// it ends: a run whose claims all ended long ago, with no progress since, is
// settled here (repos.AbandonedRunsRepository). The worker needs no report, so
// an old worker and a new Main, and the reverse, behave the same.
//
// Every replica runs the sweep. The settlement locks the run's job row with
// SKIP LOCKED and checks its state under the lock, so a run is settled once,
// by one replica, and a run that is already terminal is never written.

const (
	// abandonedRunSweepInterval is how often the sweep looks for runs.
	abandonedRunSweepInterval = time.Minute
	// abandonedRunSweepBatch bounds one pass.
	abandonedRunSweepBatch = 64
)

// abandonedRunStore settles the abandoned runs and answers the ones it did.
type abandonedRunStore interface {
	SettleAbandonedRuns(ctx context.Context, grace time.Duration, limit int) ([]repos.SettledAbandonedRun, error)
}

// mainSettledNotifier runs the after-settle hooks of a run Main settled.
type mainSettledNotifier interface {
	NotifyMainSettled(ctx context.Context, executionID string, generation uint64, outcome executionapp.SettlementOutcome)
}

type abandonedRunSettler struct {
	store    abandonedRunStore
	notifier mainSettledNotifier
	grace    time.Duration
	interval time.Duration
	logger   *slog.Logger
	settled  metric.Int64Counter
}

func newAbandonedRunSettler(store abandonedRunStore, notifier mainSettledNotifier, logger *slog.Logger) (*abandonedRunSettler, error) {
	if store == nil || notifier == nil || logger == nil {
		return nil, errors.New("abandoned run settler dependencies are required")
	}
	settled, err := otel.Meter("elitea-main").Int64Counter("elitea.runtime.abandoned_runs.settled",
		metric.WithDescription("Agent runs Main settled because their worker went away without settling them, by outcome and cause."))
	if err != nil {
		return nil, err
	}
	return &abandonedRunSettler{
		store: store, notifier: notifier, grace: repos.AbandonedRunGrace, interval: abandonedRunSweepInterval,
		logger: logger, settled: settled,
	}, nil
}

// Run sweeps until ctx ends.
func (s *abandonedRunSettler) Run(ctx context.Context) error {
	if s == nil || ctx == nil {
		return errors.New("abandoned run settler is not configured")
	}
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
			s.logger.Error("abandoned run sweep failed", "err", err)
		}
	}
}

// Sweep runs passes until one settles fewer than a batch of runs.
func (s *abandonedRunSettler) Sweep(ctx context.Context) error {
	for ctx.Err() == nil {
		runs, err := s.store.SettleAbandonedRuns(ctx, s.grace, abandonedRunSweepBatch)
		if err != nil {
			return err
		}
		for _, run := range runs {
			s.settled.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
				attribute.String("outcome", string(run.Outcome)), attribute.String("cause", run.Cause)))
			repos.LogAbandonedRun(ctx, run)
			s.notifier.NotifyMainSettled(ctx, run.ExecutionID, run.Generation, run.Outcome)
		}
		if len(runs) < abandonedRunSweepBatch {
			return nil
		}
	}
	return ctx.Err()
}
