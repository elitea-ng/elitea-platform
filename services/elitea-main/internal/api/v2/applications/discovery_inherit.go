package applications

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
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

// addWeakDescription says in a version's read shape whether the description of
// its agent is too weak for the list that a chat's Auto-discovery reads; the
// description belongs to the agent, not to the version. When it cannot be read,
// the field stays out and the client shows nothing. The caller has authorized
// the id.
func (h *Handler) addWeakDescription(ctx context.Context, schema, applicationID string, version map[string]any) {
	if h.pool == nil || schema == "" {
		return
	}
	var name, description string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(name, ''), COALESCE(description, '') FROM %s.applications WHERE id = $1`, schema),
		applicationID).Scan(&name, &description); err != nil {
		slog.WarnContext(ctx, "could not read the description of an agent for its version", slog.Any("error", err))
		return
	}
	version["discovery_weak_description"] = chatdiscovery.WeakDescription(name, description)
}
