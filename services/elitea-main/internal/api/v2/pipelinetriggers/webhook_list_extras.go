package pipelinetriggers

// What a list of webhooks shows beside each row (ADR-0069, issue 4589): the
// name of the agent or pipeline and of its version, and the state of the
// newest grant of "run without asking". Both are read for the whole list at
// once. A read that fails leaves the row without them: the list still answers,
// and the log says why.

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// webhookGrantSummary is the newest grant of a webhook, as a list shows it.
type webhookGrantSummary struct {
	ID          string    `json:"id"`
	State       string    `json:"state"`
	LapseReason string    `json:"lapse_reason,omitempty"`
	ExpiresAt   time.Time `json:"expires_at"`
	ToolCount   int       `json:"tool_count"`
}

// addListExtras fills the names and the grant summaries of a list of views, in
// the order of the rows.
func (h *Handler) addListExtras(
	ctx context.Context, route webhookRoute, caller objectids.UserID, hooks []webhookRow, views []webhookView,
) {
	if len(hooks) == 0 {
		return
	}
	names, err := h.versionNames(ctx, route.schema, hooks)
	if err != nil {
		h.log().Warn("pipelinetriggers: read the names of the versions of a webhook list", "err", err)
	}
	var grants map[uuid.UUID]webhookGrantSummary
	if h.grantStore != nil {
		ids := make([]uuid.UUID, 0, len(hooks))
		for _, hook := range hooks {
			ids = append(ids, hook.ID)
		}
		latest, err := h.grantStore.LatestForWebhooks(ctx, route.projectID, ids)
		if err != nil {
			h.log().Warn("pipelinetriggers: read the grants of a webhook list", "err", err)
		}
		grants = make(map[uuid.UUID]webhookGrantSummary, len(latest))
		for id, grant := range latest {
			grants[id] = webhookGrantSummary{
				ID: grant.ID.String(), State: grant.State, LapseReason: grant.LapseReason,
				ExpiresAt: grant.ExpiresAt, ToolCount: len(grant.Tools),
			}
		}
	}
	for i, hook := range hooks {
		isOwner := hook.OwnerID == caller
		views[i].CallerIsOwner = &isOwner
		if name, ok := names[hook.VersionID]; ok {
			views[i].ApplicationName, views[i].VersionName = name.application, name.version
		}
		if summary, ok := grants[hook.ID]; ok {
			summary := summary
			views[i].Grant = &summary
		}
	}
}

type versionName struct{ application, version string }

// versionNames reads the name of the agent or pipeline and of the version of
// each webhook. A webhook is bound through resolveRunTarget, which is reviewed
// for the platform's system application, so the rows read here cannot be the
// scorer.
func (h *Handler) versionNames(
	ctx context.Context, schema string, hooks []webhookRow,
) (map[objectids.ApplicationVersionID]versionName, error) {
	ids := make([]string, 0, len(hooks))
	for _, hook := range hooks {
		ids = append(ids, hook.VersionID.String())
	}
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
SELECT version.id::text, COALESCE(application.name, version.name), version.name
  FROM %[1]s.application_versions AS version
  JOIN %[1]s.applications AS application ON application.id = version.application_id
 WHERE version.id = ANY($1::uuid[])`, schema), ids)
	if err != nil {
		if undefinedSchemaOrTable(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make(map[objectids.ApplicationVersionID]versionName, len(hooks))
	for rows.Next() {
		var id, application, version string
		if err := rows.Scan(&id, &application, &version); err != nil {
			return nil, err
		}
		if parsed, ok := objectids.Param[objectids.ApplicationVersionID](id); ok {
			out[parsed] = versionName{application: application, version: version}
		}
	}
	return out, rows.Err()
}
