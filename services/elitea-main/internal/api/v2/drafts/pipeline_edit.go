package drafts

// pipeline_edit.go — the handlers of the four pipeline draft routes and the
// Edit with AI preparation: reading the saved version, checking the base
// revision, and choosing what the model sees.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinedraft"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// VersionReader reads one saved version of a project's application.
type VersionReader interface {
	GetVersion(ctx context.Context, projectID, applicationID, versionID string) (applications.Version, error)
}

// WithApplicationVersions enables Edit with AI.
func WithApplicationVersions(repo VersionReader) Option {
	return func(h *Handler) { h.appVersions = repo }
}

// pipelineScopeBody, pipelineDraftBody are the wire shapes of PipelineDraftScope and PipelineDraft.
type pipelineScopeBody struct {
	Mode       string   `json:"mode"`
	SentNodes  int      `json:"sent_nodes"`
	TotalNodes int      `json:"total_nodes"`
	NodeIDs    []string `json:"node_ids"`
	Summary    string   `json:"summary"`
}

type pipelineDraftBody struct {
	Instructions       string                       `json:"instructions"`
	InstructionsSHA256 string                       `json:"instructions_sha256"`
	BaseRevision       string                       `json:"base_revision,omitempty"`
	Warnings           []PipelineDraftIssue         `json:"warnings"`
	Operations         []pipelinedraft.Operation    `json:"operations"`
	Scope              pipelineScopeBody            `json:"scope"`
	Reach              []pipelinedraft.ReachItem    `json:"reach"`
	Diff               pipelinedraft.StructuralDiff `json:"diff"`
}

func scopeBody(scope pipelinedraft.Scope) pipelineScopeBody {
	mode := "skeleton"
	if scope.Whole {
		mode = "whole"
	}
	return pipelineScopeBody{Mode: mode, SentNodes: len(scope.Full), TotalNodes: scope.Total, NodeIDs: scope.Full, Summary: scope.Summary()}
}

func (h *Handler) assemble(cand *candidate, base *pipelinedraft.Doc, scope pipelinedraft.Scope, res *pipelineResources, baseHash string) *pipelineDraftBody {
	ops := cand.ops
	if ops == nil {
		ops = []pipelinedraft.Operation{}
	}
	return &pipelineDraftBody{
		Instructions: cand.yaml, InstructionsSHA256: cand.report.InstructionsSHA256, BaseRevision: baseHash,
		Warnings: reportWarnings(cand.report), Operations: ops, Scope: scopeBody(scope),
		Reach: pipelinedraft.Reach(base, cand.doc, pipelinedraft.ReachOptions{ChildKind: res.childKind}),
		Diff:  pipelinedraft.Diff(base, cand.doc),
	}
}

func trigger(requested string) string {
	if requested == "" {
		return "chat"
	}
	return requested
}

func (h *Handler) buildUser(description, trig string, res *pipelineResources) string {
	return dataSection("REQUEST", description) + dataSection("TRIGGER", trig) + dataSection("PROJECT RESOURCES", res.section())
}

// runBuild is one Build with AI click after the request was checked.
func (h *Handler) runBuild(ctx context.Context, run *pipelineRun, body generatePipelineRequest, res *pipelineResources) (*pipelineDraftBody, *pipelineFailure) {
	if _, found := credentialScanText(body.UserDescription); found {
		return nil, credentialFailure("the request holds a credential; use a {{secret.NAME}} reference and remove the value")
	}
	trig := trigger(body.Trigger)
	cand, failure := h.completeWithRepair(ctx, run, res, buildSystemPrompt(), h.buildUser(body.UserDescription, trig, res), h.buildInterpreter(trig, res))
	if failure != nil {
		return nil, failure
	}
	scope := pipelinedraft.Scope{Whole: true, Full: pipelinedraft.NodeIDs(cand.doc), Total: len(cand.doc.Nodes)}
	return h.assemble(cand, nil, scope, res, ""), nil
}

// editPlan is everything an Edit with AI click knows before the model is asked.
type editPlan struct {
	base     *pipelinedraft.Doc
	baseYAML string
	hash     string
	app      pipelineAppRef
	scope    pipelinedraft.Scope
	trigger  string
	res      *pipelineResources
	request  string
}

func notFoundFailure() *pipelineFailure {
	return &pipelineFailure{status: http.StatusNotFound, message: "the pipeline version was not found"}
}

// prepareEdit reads and checks the saved version. Every refusal here happens
// before a completion is made, and none of them says more than "not found"
// about a version the caller cannot see.
func (h *Handler) prepareEdit(r *http.Request, projectID string, body editPipelineRequest, budget int) (*editPlan, *pipelineFailure) {
	if h.appVersions == nil {
		return nil, &pipelineFailure{status: http.StatusNotImplemented, code: PipelineNotAvailableCode,
			message: "Edit with AI is not available in this deployment"}
	}
	if _, found := credentialScanText(body.UserDescription); found {
		return nil, credentialFailure("the request holds a credential; use a {{secret.NAME}} reference and remove the value")
	}
	ctx := r.Context()
	version, err := h.appVersions.GetVersion(ctx, projectID, body.ApplicationID.String(), body.VersionID.String())
	if err != nil {
		var apiErr *apierr.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return nil, notFoundFailure()
		}
		return nil, &pipelineFailure{status: http.StatusInternalServerError, message: "the pipeline version could not be read", cause: err}
	}
	if version.AgentType != "pipeline" {
		return nil, notFoundFailure()
	}
	hash := pipelinedraft.InstructionsSHA256(version.Instructions)
	if version.Status == "published" {
		return nil, &pipelineFailure{status: http.StatusConflict, code: PipelineVersionPublishedCode, currentRevision: hash,
			message: "a published version cannot be edited; make a draft version first"}
	}
	if !strings.EqualFold(hash, body.BaseRevision) {
		return nil, &pipelineFailure{status: http.StatusConflict, code: PipelineBaseMovedCode, currentRevision: hash,
			message: "the saved version changed since the editor loaded it"}
	}
	trig := trigger(body.Trigger)
	doc, err := pipelinedraft.ParseDoc(version.Name, "", trig, version.Instructions)
	if err != nil {
		return nil, &pipelineFailure{status: http.StatusUnprocessableEntity, code: PipelineInvalidCode, cause: err,
			message: "the saved pipeline cannot be read, so it cannot be edited with AI",
			issues:  []PipelineDraftIssue{{Code: "R_BASE_UNREADABLE", Message: "the saved pipeline is not valid YAML"}}}
	}
	scope, ok := pipelinedraft.ChooseScope(doc, len(version.Instructions), budget, body.SelectedNodeIDs)
	if !ok {
		return nil, &pipelineFailure{status: http.StatusUnprocessableEntity, code: PipelineOutOfScopeCode,
			message: "this pipeline is too large to send whole; select the nodes to change",
			issues:  []PipelineDraftIssue{{Code: "R_SELECT_NODES", Field: "selected_node_ids", Message: "select at least one node of the pipeline"}}}
	}
	res, failure := h.loadPipelineResources(r, projectID)
	if failure != nil {
		return nil, failure
	}
	ref := pipelineAppRef{id: body.ApplicationID, name: version.Name}
	plan := &editPlan{base: doc, baseYAML: version.Instructions, hash: hash, app: ref, scope: scope, trigger: trig, res: res}
	plan.request = plan.userMessage(body.UserDescription)
	return plan, nil
}

// userMessage lays out the delimited data sections of an Edit with AI click.
func (p *editPlan) userMessage(description string) string {
	var out strings.Builder
	out.WriteString(dataSection("REQUEST", description))
	out.WriteString(dataSection("TRIGGER", p.trigger))
	out.WriteString(dataSection("PIPELINE STATE", pipelinedraft.StateYAML(p.base)))
	out.WriteString(dataSection("PIPELINE ENTRY POINT", p.base.EntryPoint))
	shown := p.scope.Allowed()
	var full, skeleton []string
	for _, id := range pipelinedraft.NodeIDs(p.base) {
		node := pipelinedraft.NodeByID(p.base, id)
		if _, ok := shown[id]; ok || shown == nil {
			full = append(full, pipelinedraft.NodeYAML(node))
		} else {
			skeleton = append(skeleton, pipelinedraft.SkeletonLine(node))
		}
	}
	out.WriteString(dataSection("PIPELINE NODES SHOWN IN FULL", strings.Join(full, "\n")))
	if len(skeleton) > 0 {
		out.WriteString(dataSection("PIPELINE NODES NOT SHOWN (id, type and edges only)", strings.Join(skeleton, "\n")))
	}
	out.WriteString(dataSection("PROJECT RESOURCES", p.res.section()))
	return out.String()
}

// editInterpreter reads the operations of an Edit with AI answer and applies
// them to the saved document.
func (h *Handler) editInterpreter(plan *editPlan) interpreter {
	baseErrors := map[string]struct{}{}
	for _, item := range pipelinedraft.Validate(pipelinedraft.Options{Name: plan.app.name, Trigger: plan.trigger}, plan.baseYAML).Errors {
		baseErrors[issueKey(item.Rule, item.NodeID, item.Field)] = struct{}{}
	}
	return func(content string) (*candidate, []PipelineDraftIssue, string) {
		object, unreadable := modelObject(content)
		if unreadable != "" {
			return nil, nil, unreadable
		}
		var ops []pipelinedraft.Operation
		if raw, ok := object["operations"]; ok {
			encoded, _ := json.Marshal(raw)
			if err := json.Unmarshal(encoded, &ops); err != nil {
				return nil, []PipelineDraftIssue{{Code: "R_OP_INVALID", Field: "operations", Message: "operations must be a list of operation objects"}}, ""
			}
		}
		if len(ops) == 0 {
			return nil, []PipelineDraftIssue{{Code: "R_NO_OPERATIONS", Field: "operations", Message: "the answer holds no operation"}}, ""
		}
		doc, touched, refused := pipelinedraft.ApplyOperations(plan.base, ops, plan.scope.Allowed())
		if len(refused) > 0 {
			issues := make([]PipelineDraftIssue, 0, len(refused))
			for _, item := range refused {
				issues = append(issues, PipelineDraftIssue{Code: item.Rule, NodeID: item.NodeID, Field: item.Field, Message: item.Message})
			}
			return nil, issues, ""
		}
		only := map[string]struct{}{}
		for _, id := range touched {
			only[id] = struct{}{}
		}
		cand, issues := h.finishDoc(doc, plan.trigger, &plan.app, plan.res, only)
		if cand == nil {
			// A problem the saved pipeline had before the edit is not the
			// draft's: it stays a warning and does not refuse the draft.
			var own, inherited []PipelineDraftIssue
			for _, issue := range issues {
				if _, old := baseErrors[issueKey(issue.Code, issue.NodeID, issue.Field)]; old {
					inherited = append(inherited, issue)
				} else {
					own = append(own, issue)
				}
			}
			if len(own) > 0 {
				return nil, own, ""
			}
			cand = h.candidateOf(doc, plan, inherited, only)
			if cand == nil {
				return nil, issues, ""
			}
		}
		cand.ops, cand.touched = ops, touched
		return cand, nil, ""
	}
}

func issueKey(rule, node, field string) string { return rule + "\x00" + node + "\x00" + field }

// candidateOf builds the candidate of a document whose only problems were
// inherited from the saved pipeline.
func (h *Handler) candidateOf(doc *pipelinedraft.Doc, plan *editPlan, inherited []PipelineDraftIssue, only map[string]struct{}) *candidate {
	rendered, err := doc.RenderCanonicalYAML()
	if err != nil {
		return nil
	}
	report := pipelinedraft.Validate(pipelinedraft.Options{Name: plan.app.name, Trigger: plan.trigger}, rendered)
	_, ambiguous := plan.res.check(doc, only)
	inherited = append(inherited, ambiguous...)
	for _, issue := range inherited {
		report.Warnings = append(report.Warnings, pipelinedraft.Issue{Rule: issue.Code, NodeID: issue.NodeID, Field: issue.Field, Message: issue.Message, Suggestion: issue.Suggestion})
	}
	return &candidate{doc: doc, yaml: rendered, report: report}
}

func (h *Handler) runEdit(ctx context.Context, run *pipelineRun, plan *editPlan) (*pipelineDraftBody, *pipelineFailure) {
	cand, failure := h.completeWithRepair(ctx, run, plan.res, editSystemPrompt(), plan.request, h.editInterpreter(plan))
	if failure != nil {
		return nil, failure
	}
	return h.assemble(cand, plan.base, plan.scope, plan.res, plan.hash), nil
}

// writeFailure answers a refused click of a one-shot route.
func (f *pipelineFailure) write(w http.ResponseWriter) {
	switch f.status {
	case http.StatusNotFound, http.StatusBadGateway, http.StatusInternalServerError:
		body := map[string]any{"error": f.message}
		if f.code != "" {
			body["code"] = f.code
		}
		writeJSON(w, f.status, body)
	default:
		writePipelineRefusal(w, f.status, f.refusal())
	}
}

const pipelineClickTimeout = draftStreamTimeout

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
	projectID := pipelineProject(r)
	ctx, cancel := context.WithTimeout(r.Context(), pipelineClickTimeout)
	defer cancel()
	res, failure := h.loadPipelineResources(r, projectID)
	if failure != nil {
		h.finish(w, r, "generate_pipeline_draft", nil, failure)
		return
	}
	run := newPipelineRun(h, projectID, callerUserID(ctx), "build", nil)
	draft, failure := h.runBuild(ctx, run, body, res)
	h.finish(w, r, "generate_pipeline_draft", draft, failure)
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
	projectID := pipelineProject(r)
	plan, failure := h.prepareEdit(r, projectID, body, h.scopeBudget())
	if failure != nil {
		h.finish(w, r, "edit_pipeline_draft", nil, failure)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pipelineClickTimeout)
	defer cancel()
	run := newPipelineRun(h, projectID, callerUserID(ctx), "edit", nil)
	draft, failure := h.runEdit(ctx, run, plan)
	h.finish(w, r, "edit_pipeline_draft", draft, failure)
}

func (h *Handler) finish(w http.ResponseWriter, r *http.Request, route string, draft *pipelineDraftBody, failure *pipelineFailure) {
	if failure != nil {
		failure.log(r.Context(), route)
		if failure.gone {
			return
		}
		failure.write(w)
		return
	}
	writeJSON(w, http.StatusOK, draft)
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
	projectID := pipelineProject(r)
	res, failure := h.loadPipelineResources(r, projectID)
	if failure != nil {
		h.finish(w, r, "generate_pipeline_draft_stream", nil, failure)
		return
	}
	h.streamPipeline(w, r, "generate_pipeline_draft_stream", "build", func(ctx context.Context, run *pipelineRun) (*pipelineDraftBody, *pipelineFailure) {
		return h.runBuild(ctx, run, body, res)
	})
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
	plan, failure := h.prepareEdit(r, pipelineProject(r), body, h.scopeBudget())
	if failure != nil {
		h.finish(w, r, "edit_pipeline_draft_stream", nil, failure)
		return
	}
	h.streamPipeline(w, r, "edit_pipeline_draft_stream", "edit", func(ctx context.Context, run *pipelineRun) (*pipelineDraftBody, *pipelineFailure) {
		return h.runEdit(ctx, run, plan)
	})
}

// pipelineStreamError is the data of a draft.error frame of a pipeline draft.
type pipelineStreamError struct {
	Code    string               `json:"code"`
	Status  int                  `json:"status"`
	Message string               `json:"message"`
	Issues  []PipelineDraftIssue `json:"issues,omitempty"`
}

func (h *Handler) streamPipeline(w http.ResponseWriter, r *http.Request, route, purpose string,
	work func(context.Context, *pipelineRun) (*pipelineDraftBody, *pipelineFailure)) {
	frame, stop, ok := openDraftStream(w)
	if !ok {
		return
	}
	defer stop()
	ctx, cancel := context.WithTimeout(r.Context(), pipelineClickTimeout)
	defer cancel()
	run := newPipelineRun(h, pipelineProject(r), callerUserID(ctx), purpose, func(delta string) error {
		return frame(EventDraftToken, map[string]string{"text": delta})
	})
	draft, failure := work(ctx, run)
	if failure != nil {
		failure.log(r.Context(), route)
		if failure.gone || r.Context().Err() != nil {
			return
		}
		code := failure.code
		if code == "" {
			code = GatewayFailedCode
		}
		_ = frame(EventDraftError, pipelineStreamError{Code: code, Status: failure.status, Message: failure.message, Issues: failure.issues})
		return
	}
	_ = frame(EventDraftComplete, draft)
}

func (h *Handler) scopeBudget() int { return pipelinedraft.DefaultScopeBudget }
