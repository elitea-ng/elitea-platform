package applications

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryoff"
)

// inheritDiscovery gives a new version the Auto-discovery value of the version
// it is made from (ADR-0080): the version it copies its attachments from, else
// the application's newest version, else none (on). A client cannot state the
// value; versionFromBody dropped it. An unreadable source leaves it on.
func (h *Handler) inheritDiscovery(ctx context.Context, projectID, applicationID string, input *applications.Version) {
	schema, ok := tenantSchema(projectID)
	if h.pool == nil || !ok || input == nil {
		return
	}
	var off bool
	var err error
	if source := input.CopyToolsFromVersionID; source.Valid() {
		err = h.pool.QueryRow(ctx, fmt.Sprintf(
			`SELECT COALESCE((meta -> $2) IS NOT NULL AND (meta -> $2) NOT IN ('false'::jsonb, 'null'::jsonb), false)
			   FROM %s.application_versions WHERE application_id = $3 AND id = $1`, schema),
			source.String(), discoveryoff.MetaKey, applicationID).Scan(&off)
	} else {
		err = h.pool.QueryRow(ctx, fmt.Sprintf(
			`SELECT COALESCE((meta -> $1) IS NOT NULL AND (meta -> $1) NOT IN ('false'::jsonb, 'null'::jsonb), false)
			   FROM %s.application_versions WHERE application_id = $2 ORDER BY created_at DESC, id DESC LIMIT 1`, schema),
			discoveryoff.MetaKey, applicationID).Scan(&off)
	}
	if err != nil || !off {
		return
	}
	input.Meta = discoveryoff.Set(input.Meta, true)
}

// discoveryOffOf reads the Auto-discovery switch from a meta the read shapes
// hold as any.
func discoveryOffOf(meta any) bool {
	object, _ := meta.(map[string]any)
	return discoveryoff.Off(object)
}
