package drafts

// pipeline_flow.go — what one pipeline draft click does with the model's
// answer: read it as data, build the pipeline from it, check it, and give the
// model one chance to repair it. Nothing here writes to the database.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/predict"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialscan"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinedraft"
)

const (
	permissionToolkitsList = "models.applications.tools.list"
	permissionAgentsList   = "models.applications.applications.list"
	resourceScanLimit      = 200
	draftPlaceholderName   = "new-pipeline"
)

// pipelineResource is a toolkit, an agent or a pipeline of the project that
// the caller may see.
type pipelineResource struct{ name, kind, description string }

// pipelineResources are the project resources of one click, by name. A caller
// without the list permission has none: every name is then "not found", the
// same answer as a name that does not exist.
type pipelineResources struct {
	toolkits map[string]pipelineResource
	agents   map[string]pipelineResource
	order    []pipelineResource
}

func (h *Handler) callerHolds(ctx context.Context, projectID, permission string) bool {
	user, ok := auth.UserFromContext(ctx)
	if !ok || h.permissions == nil {
		return false
	}
	resolution, err := h.permissions.ResolvePermissions(ctx, user, auth.PermissionModeDefault, projectID)
	if err != nil {
		return false
	}
	for _, held := range resolution.Permissions {
		if held == permission {
			return true
		}
	}
	return false
}

func (h *Handler) loadPipelineResources(r *http.Request, projectID string) *pipelineResources {
	ctx := r.Context()
	res := &pipelineResources{toolkits: map[string]pipelineResource{}, agents: map[string]pipelineResource{}}
	if h.toolkits != nil && h.callerHolds(ctx, projectID, permissionToolkitsList) {
		if rows, _, err := h.toolkits.ListToolkits(ctx, projectID, 1, resourceScanLimit); err == nil {
			for _, row := range rows {
				name := stringField(row, "toolkit_name")
				if name == "" {
					name = stringField(row, "name")
				}
				kind := "toolkit"
				if stringField(row, "type") == mcpToolkitType {
					kind = "mcp"
				}
				res.add(res.toolkits, pipelineResource{name: name, kind: kind, description: stringField(row, "description")})
			}
		}
	}
	if h.apps != nil && h.callerHolds(ctx, projectID, permissionAgentsList) {
		for _, agentsType := range []string{"classic", "pipeline"} {
			list, err := h.apps.List(ctx, applications.ListRequest{ProjectID: projectID, AgentsType: agentsType, PageSize: resourceScanLimit})
			if err != nil {
				continue
			}
			kind := "agent"
			if agentsType == "pipeline" {
				kind = "pipeline"
			}
			for _, app := range list.Rows {
				res.add(res.agents, pipelineResource{name: app.Name, kind: kind, description: app.Description})
			}
		}
	}
	return res
}

func (res *pipelineResources) add(into map[string]pipelineResource, item pipelineResource) {
	if item.name == "" {
		return
	}
	if _, dup := into[item.name]; dup {
		return
	}
	into[item.name] = item
	res.order = append(res.order, item)
}

func (res *pipelineResources) section() string {
	var lines []string
	for _, item := range res.order {
		if len(lines) == maxResourceLines {
			break
		}
		lines = append(lines, resourceLine(item.name, item.kind, item.description))
	}
	if len(lines) == 0 {
		return "(the project has no toolkit, agent or pipeline you may use)"
	}
	return strings.Join(lines, "\n")
}

// check reports a toolkit, an agent or a pipeline that a node names and that
// the caller cannot see. The text does not say whether it exists.
func (res *pipelineResources) check(doc *pipelinedraft.Doc, only map[string]struct{}) []PipelineDraftIssue {
	var issues []PipelineDraftIssue
	for _, node := range doc.Nodes {
		id, _ := node["id"].(string)
		if only != nil {
			if _, listed := only[id]; !listed {
				continue
			}
		}
		nodeType, _ := node["type"].(string)
		switch nodeType {
		case "toolkit", "mcp":
			name, _ := node["toolkit_name"].(string)
			if _, ok := res.toolkits[name]; !ok && name != "" {
				issues = append(issues, PipelineDraftIssue{Code: "R_TOOLKIT_NOT_FOUND", NodeID: id, Field: "toolkit_name",
					Message: fmt.Sprintf("the toolkit %q was not found in this project", name), Suggestion: "Use a toolkit from the project list, or leave the node out."})
			}
		case "agent":
			name, _ := node["tool"].(string)
			if _, ok := res.agents[name]; !ok && name != "" {
				issues = append(issues, PipelineDraftIssue{Code: "R_AGENT_NOT_FOUND", NodeID: id, Field: "tool",
					Message: fmt.Sprintf("the agent or pipeline %q was not found in this project", name), Suggestion: "Use a name from the project list, or leave the node out."})
			}
		}
	}
	return issues
}

func (res *pipelineResources) childKind(alias string) string {
	if item, ok := res.agents[alias]; ok && item.kind == "pipeline" {
		return "pipeline"
	}
	return "agent"
}

// candidate is an answer that passed every check.
type candidate struct {
	doc      *pipelinedraft.Doc
	yaml     string
	report   pipelinedraft.Report
	ops      []pipelinedraft.Operation
	touched  []string
	repaired bool
}

// interpreter reads one model answer: a candidate, or the issues that keep it
// from being one. unreadable says the answer was not JSON at all.
type interpreter func(content string) (cand *candidate, issues []PipelineDraftIssue, unreadable string)

const repairIntro = "The answer you gave did not pass the checks. The problems are in the data section below, one per line. Answer again in the same format, fix every problem, and change nothing else."

// completeWithRepair makes the first completion and, when its answer does not
// pass, exactly one repair. A raw credential in an answer stops it at once.
func (h *Handler) completeWithRepair(ctx context.Context, run *pipelineRun, system, user string, read interpreter) (*candidate, *pipelineFailure) {
	messages := []predict.Message{{Role: "system", Content: system}, {Role: "user", Content: user}}
	var lastIssues []PipelineDraftIssue
	var lastUnreadable string
	for attempt := 0; attempt < 2; attempt++ {
		content, failure := run.complete(ctx, messages)
		if failure != nil {
			return nil, failure
		}
		if answerHoldsCredential(content) {
			return nil, credentialFailure("the model's answer held a credential, so it was dropped")
		}
		cand, issues, unreadable := read(content)
		if cand != nil {
			cand.repaired = attempt == 1
			return cand, nil
		}
		lastIssues, lastUnreadable = issues, unreadable
		if unreadable != "" {
			lastIssues = []PipelineDraftIssue{{Code: "R_ANSWER_FORMAT", Message: unreadable}}
		}
		messages = append(messages,
			predict.Message{Role: "assistant", Content: content},
			predict.Message{Role: "user", Content: repairIntro + "\n" + dataSection("ISSUES", issueLines(lastIssues))})
	}
	return nil, finalRefusal(lastIssues, lastUnreadable)
}

func issueLines(issues []PipelineDraftIssue) string {
	lines := make([]string, 0, len(issues))
	for _, issue := range issues {
		line := issue.Code
		if issue.NodeID != "" {
			line += " node=" + issue.NodeID
		}
		if issue.Field != "" {
			line += " field=" + issue.Field
		}
		lines = append(lines, line+": "+issue.Message)
	}
	return strings.Join(lines, "\n")
}

func credentialFailure(message string) *pipelineFailure {
	return &pipelineFailure{status: http.StatusUnprocessableEntity, code: PipelineCredentialsCode, message: message}
}

func finalRefusal(issues []PipelineDraftIssue, unreadable string) *pipelineFailure {
	failure := &pipelineFailure{status: http.StatusUnprocessableEntity, code: PipelineInvalidCode, issues: issues,
		message: "the draft is not valid after one repair; nothing was kept"}
	switch {
	case unreadable != "" && strings.Contains(unreadable, "cut off"):
		failure.code, failure.message = PipelineCutOffCode, "the model's answer was cut off; try a smaller request"
	case unreadable != "":
		failure.code, failure.message = PipelineUnparseableCode, "the model did not answer in the expected format after one repair"
	default:
		for _, issue := range issues {
			switch issue.Code {
			case "R_OUT_OF_SCOPE":
				failure.code = PipelineOutOfScopeCode
			case "R_TOO_MANY_CHANGES":
				failure.code = PipelineTooManyChangesCode
				return failure
			}
		}
	}
	return failure
}

// modelObject reads the JSON object of a model answer.
func modelObject(content string) (map[string]any, string) {
	object, err := extractJSONObject(content)
	if err != nil {
		return nil, truncatedOrUnusable(content, "the answer was not a JSON object")
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(object), &parsed); err != nil {
		return nil, truncatedOrUnusable(object, "the answer was not valid JSON")
	}
	return parsed, ""
}

func reportIssues(report pipelinedraft.Report) []PipelineDraftIssue {
	issues := make([]PipelineDraftIssue, 0, len(report.Errors))
	for _, item := range report.Errors {
		issues = append(issues, PipelineDraftIssue{Code: item.Rule, NodeID: item.NodeID, Field: item.Field, Message: item.Message, Suggestion: item.Suggestion})
	}
	return issues
}

func reportWarnings(report pipelinedraft.Report) []PipelineDraftIssue {
	warnings := make([]PipelineDraftIssue, 0, len(report.Warnings))
	for _, item := range report.Warnings {
		warnings = append(warnings, PipelineDraftIssue{Code: item.Rule, NodeID: item.NodeID, Field: item.Field, Message: item.Message, Suggestion: item.Suggestion})
	}
	return warnings
}

// refusedTypeIssues names every node of a type the model may not write.
func refusedTypeIssues(doc *pipelinedraft.Doc, only map[string]struct{}) []PipelineDraftIssue {
	var issues []PipelineDraftIssue
	for _, node := range doc.Nodes {
		id, _ := node["id"].(string)
		nodeType, _ := node["type"].(string)
		if only != nil {
			if _, listed := only[id]; !listed {
				continue
			}
		}
		if pipelinedraft.TypeRefusedForModel(nodeType) {
			issues = append(issues, PipelineDraftIssue{Code: pipelinedraft.RuleNodeNotAdded, NodeID: id, Field: "type",
				Message: "a draft cannot write a " + nodeType + " node; add it in the editor", Suggestion: "Leave the node out."})
		}
	}
	return issues
}

// finishDoc renders and checks a document the same way for both routes.
func (h *Handler) finishDoc(doc *pipelinedraft.Doc, trigger string, appID *pipelineAppRef, res *pipelineResources, only map[string]struct{}) (*candidate, []PipelineDraftIssue) {
	issues := refusedTypeIssues(doc, only)
	rendered, err := doc.RenderCanonicalYAML()
	if err != nil {
		return nil, append(issues, PipelineDraftIssue{Code: "R_RENDER", Message: "the pipeline could not be written as YAML"})
	}
	options := pipelinedraft.Options{Name: draftPlaceholderName, Trigger: trigger}
	if appID != nil {
		options.Name = appID.name
		id := appID.id
		options.ApplicationID = &id
	}
	report := pipelinedraft.Validate(options, rendered)
	issues = append(issues, reportIssues(report)...)
	issues = append(issues, res.check(doc, only)...)
	if len(issues) > 0 {
		return nil, issues
	}
	return &candidate{doc: doc, yaml: rendered, report: report}, nil
}

// pipelineAppRef is the saved pipeline an Edit works on.
type pipelineAppRef struct {
	id   objectids.ApplicationID
	name string
}

// buildInterpreter reads the answer of a Build with AI click.
func (h *Handler) buildInterpreter(trigger string, res *pipelineResources) interpreter {
	return func(content string) (*candidate, []PipelineDraftIssue, string) {
		object, unreadable := modelObject(content)
		if unreadable != "" {
			return nil, nil, unreadable
		}
		if err := validatePipelineDefinition(object); err != nil {
			return nil, []PipelineDraftIssue{{Code: "R_SCHEMA", Message: err.Error()}}, ""
		}
		doc, err := pipelinedraft.FromDefinition(object, trigger)
		if err != nil {
			return nil, []PipelineDraftIssue{{Code: "R_SCHEMA", Message: err.Error()}}, ""
		}
		cand, issues := h.finishDoc(doc, trigger, nil, res, nil)
		return cand, issues, ""
	}
}

func pipelineProject(r *http.Request) string { return chi.URLParam(r, "projectID") }

// answerHoldsCredential looks for credential material in a model answer: in
// its text, and in every field of its object. The names of the state variables
// are left out of the field walk, because a variable called "password" holds a
// type name and not a password.
func answerHoldsCredential(content string) bool {
	if _, found := credentialscan.ContainsCredentialMaterial(content); found {
		return true
	}
	object, unreadable := modelObject(content)
	if unreadable != "" {
		return false
	}
	delete(object, "state")
	_, found := credentialscan.ContainsCredentialMaterial(object)
	return found
}
