package pipelinetriggers

// What the member who was made owner reads before they accept: the agent or
// pipeline, the version, the tools it can call, the connections of the new
// owner that would not work, the filters, the last deliveries, who asked and
// how long the request has waited (ADR-0069 decision 7a).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ownerChangeToolkit is one toolkit the version can call.
type ownerChangeToolkit struct {
	ToolkitID     objectids.ToolkitID `json:"toolkit_id"`
	Name          string              `json:"name"`
	ToolkitType   string              `json:"toolkit_type"`
	SelectedTools []string            `json:"selected_tools,omitempty"`
}

// ownerChangeView is the answer of GET .../owner_change.
type ownerChangeView struct {
	WebhookID       string                         `json:"webhook_id"`
	WebhookName     string                         `json:"webhook_name"`
	TargetKind      string                         `json:"target_kind"`
	TargetName      string                         `json:"target_name"`
	ApplicationID   objectids.ApplicationID        `json:"application_id"`
	VersionID       objectids.ApplicationVersionID `json:"version_id"`
	VersionName     string                         `json:"version_name"`
	State           string                         `json:"state"`
	CurrentOwnerID  objectids.UserID               `json:"current_owner_id"`
	PendingOwnerID  *objectids.UserID              `json:"pending_owner_id,omitempty"`
	RequestedBy     *objectids.UserID              `json:"requested_by,omitempty"`
	RequestedAt     *time.Time                     `json:"requested_at,omitempty"`
	WaitedSeconds   *int64                         `json:"waited_seconds,omitempty"`
	Events          []string                       `json:"events,omitempty"`
	Toolkits        []ownerChangeToolkit           `json:"toolkits"`
	Connections     []ConnectionProblem            `json:"connection_problems"`
	LastDeliveries  []webhookDeliveryView          `json:"last_deliveries"`
	OnApprovalAfter string                         `json:"on_approval_required_after"`
}

// ownerChangeDeliveries is how many deliveries the view shows.
const ownerChangeDeliveries = 10

// GetWebhookOwnerChange answers what a change of owner would hand over. The
// member who must accept and a holder of ManagePermission may read it.
func (h *Handler) GetWebhookOwnerChange(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	caller, ok := h.seesWebhook(w, r, route, hook)
	if !ok {
		return
	}
	if hook.State != webhookStatePendingAcceptance || hook.PendingOwnerID == nil {
		writeCodedError(w, http.StatusConflict, codeNoOwnerChangePending, "the webhook has no request to change its owner")
		return
	}
	if !caller.Manages && !caller.isPendingOwner(hook) {
		writeCodedError(w, http.StatusForbidden, codeNotOwner, "only the member who was asked may read this request")
		return
	}
	view := ownerChangeView{
		WebhookID: hook.ID.String(), WebhookName: hook.Name, TargetKind: hook.TargetKind,
		ApplicationID: hook.ApplicationID, VersionID: hook.VersionID, State: hook.State,
		CurrentOwnerID: hook.OwnerID, PendingOwnerID: hook.PendingOwnerID,
		RequestedBy: hook.OwnerChangeRequestedBy, RequestedAt: hook.OwnerChangeRequestedAt,
		Events: hook.EventFilter, Toolkits: []ownerChangeToolkit{}, Connections: []ConnectionProblem{},
		OnApprovalAfter: "notify_and_wait",
	}
	if hook.OwnerChangeRequestedAt != nil {
		waited := int64(time.Since(*hook.OwnerChangeRequestedAt).Seconds())
		view.WaitedSeconds = &waited
	}
	if err := h.fillOwnerChangeView(r.Context(), route, hook, &view); err != nil {
		h.log().Error("pipelinetriggers: read a request to change an owner", "err", err)
		writeError(w, http.StatusInternalServerError, "the request could not be read")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// fillOwnerChangeView reads the parts of the view that are not on the webhook.
func (h *Handler) fillOwnerChangeView(ctx context.Context, route webhookRoute, hook webhookRow, view *ownerChangeView) error {
	err := h.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT COALESCE(application.name, version.name), version.name
  FROM %[1]s.application_versions AS version
  JOIN %[1]s.applications AS application ON application.id = version.application_id
 WHERE version.id = $1`, route.schema), hook.VersionID).Scan(&view.TargetName, &view.VersionName)
	if err != nil {
		return err
	}
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
SELECT tool.id, tool.name, tool.type, COALESCE(mapping.selected_tools, '[]'::jsonb)::text
  FROM %[1]s.entity_tool_mapping AS mapping
  JOIN %[1]s.elitea_tools AS tool ON tool.id = mapping.tool_id
 WHERE mapping.entity_version_id = $1
 ORDER BY tool.name, tool.id`, route.schema), hook.VersionID)
	if err != nil {
		if undefinedSchemaOrTable(err) {
			rows = nil
		} else {
			return err
		}
	}
	if rows != nil {
		defer rows.Close()
		for rows.Next() {
			var toolkit ownerChangeToolkit
			var selected string
			if err := rows.Scan(&toolkit.ToolkitID, &toolkit.Name, &toolkit.ToolkitType, &selected); err != nil {
				return err
			}
			toolkit.SelectedTools = selectedNames(selected)
			view.Toolkits = append(view.Toolkits, toolkit)
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if h.connections != nil && hook.PendingOwnerID != nil {
		problems, err := h.connections.CheckWebhookConnections(ctx, route.projectID, hook.VersionID, *hook.PendingOwnerID)
		if err != nil {
			return err
		}
		view.Connections = append(view.Connections, problems...)
	}
	deliveries, err := h.recentDeliveries(ctx, route.schema, hook.ID, ownerChangeDeliveries)
	if err != nil {
		return err
	}
	view.LastDeliveries = deliveries
	return nil
}

// selectedNames reads a selected_tools array; anything else is no names.
func selectedNames(raw string) []string {
	var names []string
	if json.Unmarshal([]byte(raw), &names) != nil {
		return nil
	}
	sort.Strings(names)
	return names
}
