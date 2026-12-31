package api

import (
	"context"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// withContentGuards gives the purge of a deleted project what it must not delete
// past: a picture that a row of another project names (a published, installed or
// mirrored agent shows the pictures of its source project), and the content of a
// run that a legal hold covers or that an export has not received. A guard that
// cannot be composed leaves its content alone: the purge then keeps it and says
// so (storage.ErrPicturesNotChecked).
func withContentGuards(purger *storage.ProjectContentPurger, cfg RouterConfig) *storage.ProjectContentPurger {
	if cfg.Pool == nil {
		return purger
	}
	if references, err := dbrepos.NewAgentMediaReferencesRepository(cfg.Pool); err == nil {
		purger.WithPictureReferences(references)
	}
	if runs, err := dbrepos.ComposeRunSteps(cfg.Pool); err == nil {
		purger.WithRunEvidenceKeeper(keptRuns{runs: runs, sinks: cfg.RunStepsExportSinks, grace: cfg.RunStepsExportGrace})
	}
	return purger
}

// keptRuns names the runs of a project whose content stays.
type keptRuns struct {
	runs  *dbrepos.RunSteps
	sinks []string
	grace time.Duration
}

func (k keptRuns) KeptRunIDs(ctx context.Context, project objectids.ProjectID) ([]string, error) {
	wait := runevidence.ExportWait{Sinks: k.sinks}
	if k.grace > 0 {
		wait.Until = time.Now().UTC().Add(-k.grace)
	}
	return k.runs.KeptRunIDs(ctx, project, wait)
}
