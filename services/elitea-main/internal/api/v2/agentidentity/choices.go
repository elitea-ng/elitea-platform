package agentidentity

import (
	"context"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentidentity"
)

// Choices reads the pickers of the governance pages (*repos.GovernanceChoices).
type Choices interface {
	Projects(ctx context.Context, query string, limit, offset int) (domain.ChoicePage, error)
	Agents(ctx context.Context, projectID objectids.ProjectID, query string, limit, offset int) (domain.ChoicePage, error)
	Versions(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, query string, limit, offset int) (domain.ChoicePage, error)
}

// WithChoices turns the pickers on. Without them the route answers 404.
func (h *Handler) WithChoices(choices Choices) *Handler {
	if h != nil {
		h.choices = choices
	}
	return h
}

// The kinds of the choices route.
const (
	ChoiceProject = "project"
	ChoiceAgent   = "agent"
	ChoiceVersion = "version"
)

// intParam reads an optional whole number inside bounds.
func intParam(raw string, fallback, low, high int) (int, bool) {
	if raw == "" {
		return fallback, true
	}
	value, err := strconv.Atoi(raw)
	return value, err == nil && value >= low && value <= high
}

// ChoicesOf serves GET /console/agent_identities/choices: one bounded page of
// projects, of the agents of one project, or of the versions of one agent, to
// choose by name. A project or agent that is not a GUID answers like one that
// nothing has: an empty page. Only names, ids and a status are returned.
func (h *Handler) ChoicesOf(w http.ResponseWriter, r *http.Request) {
	if h.choices == nil {
		writeError(w, http.StatusNotFound, "choices are not available")
		return
	}
	query := r.URL.Query()
	limit, okLimit := intParam(query.Get("limit"), domain.DefaultChoiceLimit, 1, domain.MaxChoiceLimit)
	offset, okOffset := intParam(query.Get("offset"), 0, 0, 1<<30)
	text := query.Get("q")
	if !okLimit || !okOffset || utf8.RuneCountInString(text) > domain.MaxChoiceQueryRunes {
		writeError(w, http.StatusBadRequest, "invalid limit, offset or q")
		return
	}
	project, projectKnown := objectids.Param[objectids.ProjectID](query.Get("project_id"))
	application, applicationKnown := objectids.Param[objectids.ApplicationID](query.Get("application_id"))
	var (
		page domain.ChoicePage
		err  error
	)
	switch query.Get("kind") {
	case ChoiceProject:
		page, err = h.choices.Projects(r.Context(), text, limit, offset)
	case ChoiceAgent:
		if query.Get("project_id") == "" {
			writeError(w, http.StatusBadRequest, "kind agent needs project_id")
			return
		}
		page, err = emptyUnless(projectKnown, func() (domain.ChoicePage, error) {
			return h.choices.Agents(r.Context(), project, text, limit, offset)
		})
	case ChoiceVersion:
		if query.Get("project_id") == "" || query.Get("application_id") == "" {
			writeError(w, http.StatusBadRequest, "kind version needs project_id and application_id")
			return
		}
		page, err = emptyUnless(projectKnown && applicationKnown, func() (domain.ChoicePage, error) {
			return h.choices.Versions(r.Context(), project, application, text, limit, offset)
		})
	default:
		writeError(w, http.StatusBadRequest, "kind must be project, agent or version")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "agent identity admin: internal error")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func emptyUnless(ok bool, read func() (domain.ChoicePage, error)) (domain.ChoicePage, error) {
	if !ok {
		return domain.ChoicePage{Rows: []domain.Choice{}}, nil
	}
	return read()
}
