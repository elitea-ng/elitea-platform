package drafts

// pipeline_draft.go — the pipeline draft routes (ADR-0037 amendment 1):
//
//	POST /generate_pipeline_draft/prompt_lib/{projectID}         Build with AI
//	POST /generate_pipeline_draft_stream/prompt_lib/{projectID}  its SSE twin
//	POST /edit_pipeline_draft/prompt_lib/{projectID}             Edit with AI
//	POST /edit_pipeline_draft_stream/prompt_lib/{projectID}      its SSE twin
//
// They sit beside the agent draft routes and follow the same pattern: a
// synchronous browser call on the caller's own permissions that makes gateway
// completions, saves nothing and calls no tool. The frames of the streams are
// the agent drafts' (draft.token, draft.complete, draft.error).

import (
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The machine codes of a refused pipeline draft.
const (
	PipelineRequestInvalidCode    = "pipeline_draft_request_invalid"
	PipelineUnparseableCode       = "pipeline_draft_unparseable"
	PipelineCutOffCode            = "pipeline_draft_cut_off"
	PipelineInvalidCode           = "pipeline_draft_invalid"
	PipelineCredentialsCode       = "pipeline_draft_credentials"
	PipelineOutOfScopeCode        = "pipeline_draft_out_of_scope"
	PipelineTooManyChangesCode    = "pipeline_draft_too_many_changes"
	PipelineBaseMovedCode         = "pipeline_draft_base_moved"
	PipelineVersionPublishedCode  = "pipeline_version_published"
	PipelineNotAvailableCode      = "pipeline_draft_not_available"
	PipelineBudgetCode            = "pipeline_draft_budget"
	PipelineSchemaUnavailableCode = "pipeline_schema_unavailable"
)

// maxPipelineDescriptionRunes bounds the description of a request.
const maxPipelineDescriptionRunes = 16384

var baseRevisionPattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// PipelineDraftIssue is one problem of a draft or of a request.
type PipelineDraftIssue struct {
	Code       string `json:"code"`
	NodeID     string `json:"node_id,omitempty"`
	Field      string `json:"field,omitempty"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion,omitempty"`
}

// pipelineRefusal is the body of a refused pipeline draft.
type pipelineRefusal struct {
	Error           string               `json:"error"`
	Code            string               `json:"code"`
	Issues          []PipelineDraftIssue `json:"issues,omitempty"`
	CurrentRevision string               `json:"current_revision,omitempty"`
}

func writePipelineRefusal(w http.ResponseWriter, status int, refusal pipelineRefusal) {
	writeJSON(w, status, refusal)
}

type generatePipelineRequest struct {
	UserDescription string `json:"user_description"`
	Trigger         string `json:"trigger"`
}

type editPipelineRequest struct {
	UserDescription string                         `json:"user_description"`
	ApplicationID   objectids.ApplicationID        `json:"application_id"`
	VersionID       objectids.ApplicationVersionID `json:"version_id"`
	BaseRevision    string                         `json:"base_revision"`
	SelectedNodeIDs []string                       `json:"selected_node_ids"`
	Trigger         string                         `json:"trigger"`
}

func requestIssue(field, message string) PipelineDraftIssue {
	return PipelineDraftIssue{Code: "R_REQUEST_FIELD", Field: field, Message: message}
}

// checkDescriptionAndTrigger is the part of a request both routes share.
func checkDescriptionAndTrigger(description, trigger string) []PipelineDraftIssue {
	var issues []PipelineDraftIssue
	switch {
	case strings.TrimSpace(description) == "":
		issues = append(issues, requestIssue("user_description", "user_description is required"))
	case utf8.RuneCountInString(description) > maxPipelineDescriptionRunes:
		issues = append(issues, requestIssue("user_description", "user_description is longer than 16384 characters"))
	}
	switch trigger {
	case "", "chat", "schedule", "webhook":
	default:
		issues = append(issues, requestIssue("trigger", "trigger must be chat, schedule or webhook"))
	}
	return issues
}

func (r generatePipelineRequest) issues() []PipelineDraftIssue {
	return checkDescriptionAndTrigger(r.UserDescription, r.Trigger)
}

func (r editPipelineRequest) issues() []PipelineDraftIssue {
	issues := checkDescriptionAndTrigger(r.UserDescription, r.Trigger)
	if r.ApplicationID.IsZero() {
		issues = append(issues, requestIssue("application_id", "application_id is required"))
	}
	if r.VersionID.IsZero() {
		issues = append(issues, requestIssue("version_id", "version_id is required"))
	}
	if !baseRevisionPattern.MatchString(r.BaseRevision) {
		issues = append(issues, requestIssue("base_revision", "base_revision must be the 64 hex characters of the SHA-256 of the version's instructions"))
	}
	return issues
}

// requestRefusal answers a request that lacks a field or has a bad one. A
// body that is not JSON was refused as 400 by decodeBody before this.
func requestRefusal(w http.ResponseWriter, issues []PipelineDraftIssue) {
	writePipelineRefusal(w, http.StatusUnprocessableEntity, pipelineRefusal{
		Error: "the request is not complete: " + issues[0].Message, Code: PipelineRequestInvalidCode, Issues: issues,
	})
}

// notConfigured answers a deployment with no gateway.
func (h *Handler) pipelineGatewayMissing(w http.ResponseWriter) bool {
	if h.completer != nil {
		return false
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"error": "the LLM gateway is not configured: LLM_GATEWAY_URL is empty, so no completion backend is composed",
		"code":  NotConfiguredCode,
	})
	return true
}

// GeneratePipelineDraft serves POST /generate_pipeline_draft/prompt_lib/{projectID}.
func (h *Handler) GeneratePipelineDraft(w http.ResponseWriter, r *http.Request) {
	var body generatePipelineRequest
	if !decodeBody(w, r, &body) {
		return
	}
	if issues := body.issues(); len(issues) > 0 {
		requestRefusal(w, issues)
		return
	}
	if h.pipelineGatewayMissing(w) {
		return
	}
	pipelineDraftNotAvailable(w)
}

// GeneratePipelineDraftStream serves POST /generate_pipeline_draft_stream/prompt_lib/{projectID}.
func (h *Handler) GeneratePipelineDraftStream(w http.ResponseWriter, r *http.Request) {
	var body generatePipelineRequest
	if !decodeBody(w, r, &body) {
		return
	}
	if issues := body.issues(); len(issues) > 0 {
		requestRefusal(w, issues)
		return
	}
	if h.pipelineGatewayMissing(w) {
		return
	}
	pipelineDraftNotAvailable(w)
}

// EditPipelineDraft serves POST /edit_pipeline_draft/prompt_lib/{projectID}.
func (h *Handler) EditPipelineDraft(w http.ResponseWriter, r *http.Request) {
	var body editPipelineRequest
	if !decodeBody(w, r, &body) {
		return
	}
	if issues := body.issues(); len(issues) > 0 {
		requestRefusal(w, issues)
		return
	}
	if h.pipelineGatewayMissing(w) {
		return
	}
	pipelineDraftNotAvailable(w)
}

// EditPipelineDraftStream serves POST /edit_pipeline_draft_stream/prompt_lib/{projectID}.
func (h *Handler) EditPipelineDraftStream(w http.ResponseWriter, r *http.Request) {
	var body editPipelineRequest
	if !decodeBody(w, r, &body) {
		return
	}
	if issues := body.issues(); len(issues) > 0 {
		requestRefusal(w, issues)
		return
	}
	if h.pipelineGatewayMissing(w) {
		return
	}
	pipelineDraftNotAvailable(w)
}

// pipelineDraftNotAvailable is the typed "not yet" answer of a route whose
// draft is not built in this deployment.
func pipelineDraftNotAvailable(w http.ResponseWriter) {
	writePipelineRefusal(w, http.StatusNotImplemented, pipelineRefusal{
		Error: "pipeline drafts are not available yet", Code: PipelineNotAvailableCode,
	})
}
