package toolkits

// Who an Inventory toolkit's automatic refresh runs as (issue 4213, review
// round 1).
//
// Every write of a toolkit that goes through this handler is one a person
// made: a PUT or PATCH of the web app, an API token, the administration MCP
// (which shares this handler instance), and a create. After the write, the
// authenticated principal is recorded by the SERVER as the person each
// switched-on source runs as, unless the scope is the one another person
// confirmed (inventoryrefresh.Recorder). No client field names the person.
// A path that writes a toolkit without this handler (import, fork, copy,
// marketplace) records nobody, so what it carries is read as not confirmed.

import (
	"context"
	"log/slog"
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// InventoryRefreshRecorder records the person who saved an Inventory toolkit.
type InventoryRefreshRecorder interface {
	Record(ctx context.Context, project objectids.ProjectID, toolkit objectids.ToolkitID, actorUserID int64, settings map[string]any) error
}

// WithInventoryRefreshGrants installs the recorder. Nil records nothing, and
// then every switched-on source reads as not confirmed.
func WithInventoryRefreshGrants(recorder InventoryRefreshRecorder) Option {
	return func(h *Handler) { h.refreshGrants = recorder }
}

// recordInventoryRefresh records the caller for the toolkit just written. A
// failure is logged and leaves the source unconfirmed, which is the safe side:
// the refresh then does not run.
func (h *Handler) recordInventoryRefresh(ctx context.Context, projectID string, item map[string]any) {
	if h.refreshGrants == nil {
		return
	}
	if toolkitType, _ := item["type"].(string); toolkitType != "inventory" {
		return
	}
	user, _ := auth.UserFromContext(ctx)
	actor, actorErr := strconv.ParseInt(user.ID, 10, 64)
	project, projectErr := objectids.ParseProjectID(projectID)
	toolkit, toolkitErr := objectids.ParseToolkitID(idText(item["id"]))
	if actorErr != nil || projectErr != nil || toolkitErr != nil || actor <= 0 || !project.Valid() || !toolkit.Valid() {
		return
	}
	settings := settingsOf(item)
	if settings == nil {
		return
	}
	if err := h.refreshGrants.Record(ctx, project, toolkit, actor, settings); err != nil {
		slog.WarnContext(ctx, "inventory refresh confirmation was not recorded", "reason", "unavailable")
	}
}

func idText(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case int32:
		return strconv.FormatInt(int64(typed), 10)
	case float64:
		return strconv.FormatInt(int64(typed), 10)
	}
	return ""
}
