package toolkits

import (
	"context"
	"errors"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkitrun"
	toolkitcalltoolapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcalltool"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/go-chi/chi/v5"
)

type toolResultReader interface {
	ReadToolRun(context.Context, toolkitcalltoolapp.ResultRequest) (toolkitcalltoolapp.RunOutcome, bool, error)
}

func (h *Handler) TestToolResult(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	reader, ok := h.toolRuns.(toolResultReader)
	if !ok {
		toolkitrun.WriteUnavailable(w)
		return
	}
	user, found := auth.UserFromContext(r.Context())
	if !found {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication required"})
		return
	}
	actorID, ok := user.OwningUserID()
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication required"})
		return
	}
	projectID, _ := objectids.ParseProjectID(chi.URLParam(r, "projectID"))
	toolkitID, _ := objectids.ParseToolkitID(chi.URLParam(r, "toolID"))
	request := toolkitcalltoolapp.ResultRequest{ProjectID: projectID, ActorUserID: actorID, ToolkitID: toolkitID, ExecutionID: chi.URLParam(r, "executionID")}
	switch r.URL.Query().Get("lookup") {
	case "", "execution":
	case "request":
		request.RequestKey, request.ExecutionID = request.ExecutionID, ""
	default:
		toolkitrun.WriteInvalidRequest(w)
		return
	}
	if request.Validate() != nil {
		toolkitrun.WriteInvalidRequest(w)
		return
	}
	result, pending, err := reader.ReadToolRun(r.Context(), request)
	if errors.Is(err, toolkitcalltoolapp.ErrToolRunNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "tool run not found"})
		return
	}
	if err != nil {
		toolkitrun.WriteRequestError(w, r, err)
		return
	}
	if pending {
		writeJSON(w, http.StatusAccepted, map[string]any{"pending": true, "task_id": result.ExecutionID})
		return
	}
	toolkitrun.WriteOutcome(w, result)
}
