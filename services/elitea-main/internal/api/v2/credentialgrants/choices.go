package credentialgrants

import (
	"context"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentidentity"
)

// ToolkitChoices reads the toolkits of a project by name (*repos.GovernanceChoices).
type ToolkitChoices interface {
	Toolkits(ctx context.Context, projectID objectids.ProjectID, query string, limit, offset int) (agentidentity.ChoicePage, error)
}

// WithToolkitChoices turns the toolkit picker on. Without it the route answers 404.
func (h *Handler) WithToolkitChoices(choices ToolkitChoices) *Handler {
	if h != nil {
		h.toolkits = choices
	}
	return h
}

// ToolkitsOf serves GET /projects/{projectID}/credential_grants/toolkits: one
// bounded page of the toolkits of the path project, to choose by name when a
// grant is made. The path project is the only one read: the caller's
// permission was resolved in it. A toolkit's settings are never returned.
func (h *Handler) ToolkitsOf(w http.ResponseWriter, r *http.Request) {
	if h.toolkits == nil {
		writeError(w, http.StatusNotFound, "choices are not available")
		return
	}
	query := r.URL.Query()
	number := func(name string, fallback, low, high int) (int, bool) {
		raw := query.Get(name)
		if raw == "" {
			return fallback, true
		}
		value, err := strconv.Atoi(raw)
		return value, err == nil && value >= low && value <= high
	}
	limit, okLimit := number("limit", agentidentity.DefaultChoiceLimit, 1, agentidentity.MaxChoiceLimit)
	offset, okOffset := number("offset", 0, 0, 1<<30)
	text := query.Get("q")
	if !okLimit || !okOffset || utf8.RuneCountInString(text) > agentidentity.MaxChoiceQueryRunes {
		writeError(w, http.StatusBadRequest, "invalid limit, offset or q")
		return
	}
	project, known := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !known {
		writeJSON(w, http.StatusOK, agentidentity.ChoicePage{Rows: []agentidentity.Choice{}})
		return
	}
	page, err := h.toolkits.Toolkits(r.Context(), project, text, limit, offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "credential grants admin: internal error")
		return
	}
	writeJSON(w, http.StatusOK, page)
}
