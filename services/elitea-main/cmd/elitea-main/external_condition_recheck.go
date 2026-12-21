package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	v2pipelinetriggers "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// pipelineExternalConditionRecheck gives a pipeline trigger of the
// `external_condition_recheck` target its one effect: moving the next poll of
// a waiting target to now (ADR-0045 Amendment 1, A1.7). The platform setting
// external_wait_webhook_recheck is read on every delivery, so turning it off
// takes effect at once and changes only how soon a run resumes.
func pipelineExternalConditionRecheck(pool *pgxpool.Pool) (v2pipelinetriggers.Option, error) {
	rechecks, err := repos.NewRecheckPool(pool)
	if err != nil {
		return nil, fmt.Errorf("compose the webhook re-check: %w", err)
	}
	settings := platformconfig.ExternalWaitSettingsSource{Pool: pool}
	enabled := func(ctx context.Context) (bool, error) {
		current, err := settings.Get(ctx)
		if err != nil {
			return false, err
		}
		return current.Enabled && current.WebhookRecheck, nil
	}
	return v2pipelinetriggers.WithExternalConditionRecheck(rechecks, enabled), nil
}
