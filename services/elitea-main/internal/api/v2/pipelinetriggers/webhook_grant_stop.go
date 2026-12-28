package pipelinetriggers

// Stopping the runs of a grant that ended (ADR-0069 decision 14, issue 4587).
//
// A run that already started under a grant carries the grant in its own
// chain. When the grant ends (a withdrawal, a lapse, a switch), those runs must
// not go on without asking. The server cancels them: it marks their jobs
// cancelled, and the worker learns of it at its next lease renewal, as for
// every other stop. A run cancelled this way is a run that stopped, never a run
// that carried on with a grant the owner no longer holds.

import (
	"context"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// stopGrantRuns cancels the running jobs of every open chain that started under
// one of the grants. It never fails the caller: a failure is logged, and the
// grant is already ended, so no new run can start under it.
func (h *Handler) stopGrantRuns(ctx context.Context, _ objectids.ProjectID, grantIDs []string) {
	if h == nil || h.pool == nil || len(grantIDs) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	stopped, err := repos.StopWebhookGrantRuns(ctx, h.pool, grantIDs)
	if err != nil {
		h.log().Error("pipelinetriggers: could not stop the runs of an ended grant", "err", err)
		return
	}
	if stopped > 0 {
		h.log().Info("pipelinetriggers: stopped the runs of an ended grant", "runs", stopped)
	}
}
