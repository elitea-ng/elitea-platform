package evaluation

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// importFormOverheadBytes covers the multipart boundaries and part headers.
const importFormOverheadBytes = 16 << 10 // 16 KiB

// caseImportResponse is the answer of an import: every stored case.
type caseImportResponse struct {
	Imported int           `json:"imported"`
	Cases    []DatasetCase `json:"cases"`
}

// ImportCases stores the cases of one CSV or JSON file, or none of them.
func (h *DatasetHandler) ImportCases(w http.ResponseWriter, r *http.Request) {
	filename, content, err := readImportFile(w, r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	cases, err := ParseCaseImport(filename, content)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	stored, err := h.repo.ImportCases(r.Context(),
		chi.URLParam(r, "projectID"), chi.URLParam(r, "datasetID"), cases)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, caseImportResponse{Imported: len(stored), Cases: stored})
}

// readImportFile reads the `file` part of the form, bounded before and after
// the form is parsed.
func readImportFile(w http.ResponseWriter, r *http.Request) (string, []byte, error) {
	tooLarge := &apierr.APIError{Status: http.StatusRequestEntityTooLarge, Code: "bad_request",
		Message: fmt.Sprintf("the file is too large: an import file has at most %d KiB", MaxImportFileBytes>>10)}

	r.Body = http.MaxBytesReader(w, r.Body, MaxImportFileBytes+importFormOverheadBytes)
	if err := r.ParseMultipartForm(MaxImportFileBytes + importFormOverheadBytes); err != nil {
		var overLimit *http.MaxBytesError
		if errors.As(err, &overLimit) {
			return "", nil, tooLarge
		}
		return "", nil, apierr.BadRequest("send the file as multipart/form-data in the field \"file\"")
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	file, header, err := r.FormFile("file")
	if err != nil {
		return "", nil, apierr.BadRequest("select a file to import")
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, MaxImportFileBytes+1))
	if err != nil {
		return "", nil, apierr.BadRequest("the file could not be read")
	}
	if len(content) > MaxImportFileBytes {
		return "", nil, tooLarge
	}
	return header.Filename, content, nil
}

// ListCaseTurns lists the chat turns or runs of one agent that the caller may
// read, so the caller can select one for a case.
func (h *DatasetHandler) ListCaseTurns(w http.ResponseWriter, r *http.Request) {
	filter, err := caseTurnFilter(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	page, err := h.repo.ListCaseTurns(r.Context(), chi.URLParam(r, "projectID"), filter)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if page.Rows == nil {
		page.Rows = []CaseTurn{}
	}
	writeJSON(w, http.StatusOK, page)
}

func caseTurnFilter(r *http.Request) (CaseTurnFilter, error) {
	application, err := strconv.ParseInt(chi.URLParam(r, "applicationID"), 10, 32)
	if err != nil || application <= 0 {
		return CaseTurnFilter{}, apierr.BadRequest("application id must be a positive integer")
	}
	query := r.URL.Query()
	filter := CaseTurnFilter{
		ApplicationID: objectids.ApplicationIDFromInt64(application),
		Kind:          query.Get("kind"),
		Query:         strings.TrimSpace(query.Get("query")),
		Limit:         DefaultCaseTurnLimit,
	}
	if filter.Kind == "" {
		filter.Kind = CaseTurnKindChats
	}
	if filter.Kind != CaseTurnKindChats && filter.Kind != CaseTurnKindRuns {
		return CaseTurnFilter{}, apierr.BadRequest("kind must be chats or runs")
	}
	if !utf8.ValidString(filter.Query) || strings.ContainsRune(filter.Query, 0) ||
		utf8.RuneCountInString(filter.Query) > MaxCaseTurnQueryRunes {
		return CaseTurnFilter{}, apierr.BadRequest(fmt.Sprintf("query must be text of at most %d characters", MaxCaseTurnQueryRunes))
	}
	if raw := query.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > MaxCaseTurnLimit {
			return CaseTurnFilter{}, apierr.BadRequest(fmt.Sprintf("limit must be a whole number between 1 and %d", MaxCaseTurnLimit))
		}
		filter.Limit = limit
	}
	if raw := query.Get("offset"); raw != "" {
		offset, err := strconv.Atoi(raw)
		if err != nil || offset < 0 || offset > MaxCaseTurnOffset {
			return CaseTurnFilter{}, apierr.BadRequest(fmt.Sprintf("offset must be a whole number between 0 and %d", MaxCaseTurnOffset))
		}
		filter.Offset = offset
	}
	return filter, nil
}

// caseFromTurnInput is the whole body: the id of the agent's answer, and the
// confirmation a private chat needs. The body is strict, so a client that
// sends text gets a refusal, not a silent drop.
type caseFromTurnInput struct {
	MessageID          string `json:"message_id"`
	ConfirmPrivateCopy bool   `json:"confirm_private_copy"`
}

// AddCaseFromTurn stores one chat turn or run as a case.
func (h *DatasetHandler) AddCaseFromTurn(w http.ResponseWriter, r *http.Request) {
	var input caseFromTurnInput
	if !decodeStrict(w, r, &input) {
		return
	}
	id, err := uuid.Parse(input.MessageID)
	if err != nil {
		apierr.Write(w, apierr.BadRequest("message_id must be the id of an agent's answer"))
		return
	}
	created, err := h.repo.AddCaseFromTurn(r.Context(),
		chi.URLParam(r, "projectID"), chi.URLParam(r, "datasetID"), id.String(), input.ConfirmPrivateCopy)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}
