package configurations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// A project restore (issue 3920) writes saved credentials through THE create
// route and THE delete route of this handler, run in process for the person who
// restores. It is the one function that the route itself uses, not a copy: the
// same checks (retired and keyless types, required fields, guarded types and the
// tracing rule for that person, the saved-value and self-reference rules), the
// same vault write of every password field, the same admission of status_ok
// (own-provider policy included) and the same change notice after the commit.

// CredentialWrite is one credential for CreateCredential. Data holds the values
// themselves, as a person would send them; the route moves each password field
// into the vault.
type CredentialWrite struct {
	Title string
	Label string
	Type  string
	// Section is the section that the file names. It must be the section of the
	// type and one of the allowed sections.
	Section string
	Data    map[string]any
	Meta    map[string]any
}

// CredentialCreated is a credential that the route wrote.
type CredentialCreated struct {
	ID       objectids.ConfigurationID
	Title    string
	Section  string
	StatusOK bool
	// HiddenNames are the names in the vault that the row refers to.
	HiddenNames []string
}

// CredentialRefusal is a credential that the route did not write, with the
// answer of the route. Status is 0 when the refusal comes from a check made
// before the route.
type CredentialRefusal struct {
	Status int
	// Kind is "type" (a type that is not allowed here), "not_allowed" (the person
	// may not write it) or "invalid" (the route found it not valid).
	Kind string
}

func (r *CredentialRefusal) Error() string {
	return fmt.Sprintf("credential refused: %s (status %d)", r.Kind, r.Status)
}

// recorder keeps the answer of a handler that was called in process.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}
func (r *recorder) Write(data []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(data)
}

// inProcess calls a handler of this package as the person, in the project.
func (h *Handler) inProcess(ctx context.Context, method string, project objectids.ProjectID, person objectids.UserID, params map[string]string, body []byte, serve http.HandlerFunc) (*recorder, error) {
	id := person.String()
	ctx = auth.ContextWithUser(ctx, auth.User{ID: id, UserID: id})
	route := chi.NewRouteContext()
	route.URLParams.Add("projectID", project.String())
	for key, value := range params {
		route.URLParams.Add(key, value)
	}
	ctx = context.WithValue(ctx, chi.RouteCtxKey, route)
	request, err := http.NewRequestWithContext(ctx, method, "/in-process", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	out := &recorder{header: http.Header{}}
	serve(out, request)
	if out.status == 0 {
		out.status = http.StatusOK
	}
	return out, nil
}

// CreateCredential writes one credential through the create route. A row that
// the route refuses comes back as a *CredentialRefusal; any other error is a
// failure of the store.
func (h *Handler) CreateCredential(ctx context.Context, project objectids.ProjectID, person objectids.UserID, row CredentialWrite, allowedSections []string) (CredentialCreated, error) {
	if h == nil || h.catalog == nil {
		return CredentialCreated{}, errors.New("configurations: the catalogue is not available")
	}
	entry, known := h.catalog.EntryByType(strings.TrimSpace(row.Type))
	if !known || !slices.Contains(allowedSections, entry.Section) || (row.Section != "" && row.Section != entry.Section) {
		return CredentialCreated{}, &CredentialRefusal{Kind: "type"}
	}
	body := map[string]any{
		"elitea_title": row.Title, "label": row.Label, "type": entry.Type, "data": row.Data, "shared": false,
	}
	if row.Meta != nil {
		body["meta"] = row.Meta
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return CredentialCreated{}, &CredentialRefusal{Kind: "invalid"}
	}
	answer, err := h.inProcess(ctx, http.MethodPost, project, person, nil, encoded, h.Create)
	if err != nil {
		return CredentialCreated{}, err
	}
	switch {
	case answer.status == http.StatusCreated:
	case answer.status == http.StatusForbidden || answer.status == http.StatusUnauthorized:
		return CredentialCreated{}, &CredentialRefusal{Status: answer.status, Kind: "not_allowed"}
	case answer.status >= 400 && answer.status < 500:
		return CredentialCreated{}, &CredentialRefusal{Status: answer.status, Kind: "invalid"}
	default:
		return CredentialCreated{}, fmt.Errorf("configurations: the create route answered %d", answer.status)
	}
	var created Configuration
	if err := json.Unmarshal(answer.body.Bytes(), &created); err != nil || !created.ID.Valid() {
		return CredentialCreated{}, errors.New("configurations: the create route answered an unreadable row")
	}
	h.announceCredentialRow(ctx, project, created.Section, created.ID)
	return CredentialCreated{
		ID: created.ID, Title: created.Name, Section: created.Section, StatusOK: created.StatusOK,
		HiddenNames: configurationapp.CurrentHiddenSecretReferences(created.Data),
	}, nil
}

// DeleteCredential removes one credential through the delete route, which also
// takes out the vault values that only that row used. A row that is already gone
// is not an error.
func (h *Handler) DeleteCredential(ctx context.Context, project objectids.ProjectID, person objectids.UserID, id objectids.ConfigurationID) error {
	if h == nil {
		return errors.New("configurations: the handler is not available")
	}
	answer, err := h.inProcess(ctx, http.MethodDelete, project, person, map[string]string{"configID": id.String()}, nil, h.Delete)
	if err != nil {
		return err
	}
	if answer.status == http.StatusNoContent || answer.status == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("configurations: the delete route answered %d", answer.status)
}
