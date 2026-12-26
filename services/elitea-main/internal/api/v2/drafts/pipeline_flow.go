package drafts

// pipeline_flow.go — what one pipeline draft click does with the model's
// answer: read it as data, build the pipeline from it, check it, and give the
// model one chance to repair it. Nothing here writes to the database.

import (
	"context"
	"encoding/json"
	"errors"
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

// pipelineResources are the project resources of one click. The bounded list
// is what the model is shown; a name the draft uses that is not in it is looked
// up exactly (see resolve). A caller without the list permission has none:
// every name is then "not found", the same answer as a name that does not
// exist. A read that fails is not "not found": it sets fault, and the click
// ends as an error.
type pipelineResources struct {
	ctx       context.Context
	h         *Handler
	projectID string

	toolkits map[string]pipelineResource
	agents   map[string]pipelineResource
	order    []pipelineResource
	// counts is how many listed resources carry each name.
	toolkitCounts map[string]int
	agentCounts   map[string]int
	// complete says the list holds every resource of its kind, so a name that
	// is not in it does not exist.
	toolkitsComplete, agentsComplete bool
	mayToolkits, mayAgents           bool
	cache                            map[string]int
	fault                            *pipelineFailure
}

func readFailure(what string, err error) *pipelineFailure {
	return &pipelineFailure{status: http.StatusInternalServerError, message: what, cause: err}
}

// callerHolds reports whether the caller holds a permission in the project. A
// caller the resolver knows to hold nothing holds nothing; a resolver that
// fails is an error, not a "no".
func (h *Handler) callerHolds(ctx context.Context, projectID, permission string) (bool, error) {
	user, ok := auth.UserFromContext(ctx)
	if !ok || h.permissions == nil {
		return false, nil
	}
	resolution, err := h.permissions.ResolvePermissions(ctx, user, auth.PermissionModeDefault, projectID)
	if err != nil {
		if errors.Is(err, auth.ErrPermissionDenied) {
			return false, nil
		}
		return false, err
	}
	for _, held := range resolution.Permissions {
		if held == permission {
			return true, nil
		}
	}
	return false, nil
}

// loadPipelineResources reads the bounded lists. It answers a failure when a
// permission or a list cannot be read; no completion has been made then.
func (h *Handler) loadPipelineResources(r *http.Request, projectID string) (*pipelineResources, *pipelineFailure) {
	ctx := r.Context()
	res := &pipelineResources{ctx: ctx, h: h, projectID: projectID,
		toolkits: map[string]pipelineResource{}, agents: map[string]pipelineResource{},
		toolkitCounts: map[string]int{}, agentCounts: map[string]int{}, cache: map[string]int{}}
	if h.toolkits != nil {
		held, err := h.callerHolds(ctx, projectID, permissionToolkitsList)
		if err != nil {
			return nil, readFailure("the permissions of the caller could not be read", err)
		}
		res.mayToolkits = held
	}
	if h.apps != nil {
		held, err := h.callerHolds(ctx, projectID, permissionAgentsList)
		if err != nil {
			return nil, readFailure("the permissions of the caller could not be read", err)
		}
		res.mayAgents = held
	}
	if res.mayToolkits {
		rows, total, err := h.toolkits.ListToolkits(ctx, projectID, 1, resourceScanLimit)
		if err != nil {
			return nil, readFailure("the toolkits of the project could not be read", err)
		}
		res.toolkitsComplete = total <= len(rows)
		for _, row := range rows {
			kind := "toolkit"
			if stringField(row, "type") == mcpToolkitType {
				kind = "mcp"
			}
			res.add(res.toolkits, res.toolkitCounts, pipelineResource{name: toolkitRowName(row), kind: kind, description: stringField(row, "description")})
		}
	}
	if res.mayAgents {
		res.agentsComplete = true
		for _, agentsType := range []string{"classic", "pipeline"} {
			list, err := h.apps.List(ctx, applications.ListRequest{ProjectID: projectID, AgentsType: agentsType, PageSize: resourceScanLimit})
			if err != nil {
				return nil, readFailure("the agents of the project could not be read", err)
			}
			if list.Total > len(list.Rows) {
				res.agentsComplete = false
			}
			kind := "agent"
			if agentsType == "pipeline" {
				kind = "pipeline"
			}
			for _, app := range list.Rows {
				res.add(res.agents, res.agentCounts, pipelineResource{name: app.Name, kind: kind, description: app.Description})
			}
		}
	}
	return res, nil
}

func toolkitRowName(row map[string]any) string {
	if name := stringField(row, "toolkit_name"); name != "" {
		return name
	}
	return stringField(row, "name")
}

func (res *pipelineResources) add(into map[string]pipelineResource, counts map[string]int, item pipelineResource) {
	if item.name == "" {
		return
	}
	counts[item.name]++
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

// maxLookupPages bounds the exact lookup of one name.
const maxLookupPages = 200

// resolve says how many resources of the kind ("toolkit" or "agent") carry the
// name and the caller may see. A name inside a complete list is counted from
// it. Otherwise the readers are asked for that one name, page by page, and the
// answer is remembered for the click. A failed read sets res.fault and answers
// 0; the callers must look at fault before they call 0 "not found".
func (res *pipelineResources) resolve(kind, name string) int {
	may, counts, complete := res.mayToolkits, res.toolkitCounts, res.toolkitsComplete
	if kind == "agent" {
		may, counts, complete = res.mayAgents, res.agentCounts, res.agentsComplete
	}
	if !may || res.fault != nil {
		return 0
	}
	if complete {
		return counts[name]
	}
	key := kind + "\x00" + name
	if n, done := res.cache[key]; done {
		return n
	}
	var n int
	var err error
	if kind == "agent" {
		n, err = res.lookupAgents(name)
	} else {
		n, err = res.lookupToolkits(name)
	}
	if err != nil {
		res.fault = readFailure("a resource of the project could not be looked up", err)
		return 0
	}
	res.cache[key] = n
	return n
}

func (res *pipelineResources) lookupToolkits(name string) (int, error) {
	matches := 0
	for page := 1; page <= maxLookupPages; page++ {
		rows, total, err := res.h.toolkits.ListToolkits(res.ctx, res.projectID, page, resourceScanLimit)
		if err != nil {
			return 0, err
		}
		for _, row := range rows {
			if toolkitRowName(row) == name {
				matches++
			}
		}
		if len(rows) < resourceScanLimit || page*resourceScanLimit >= total {
			return matches, nil
		}
	}
	return 0, errors.New("the toolkit lookup ran past its page bound")
}

func (res *pipelineResources) lookupAgents(name string) (int, error) {
	matches := 0
	for _, agentsType := range []string{"classic", "pipeline"} {
		done := false
		for page := 1; page <= maxLookupPages && !done; page++ {
			list, err := res.h.apps.List(res.ctx, applications.ListRequest{ProjectID: res.projectID, AgentsType: agentsType, Search: name, Page: page, PageSize: resourceScanLimit})
			if err != nil {
				return 0, err
			}
			for _, app := range list.Rows {
				if app.Name == name {
					matches++
				}
			}
			done = len(list.Rows) < resourceScanLimit || page*resourceScanLimit >= list.Total
			if page == maxLookupPages && !done {
				return 0, errors.New("the agent lookup ran past its page bound")
			}
		}
	}
	return matches, nil
}

// check reports a toolkit, an agent or a pipeline that a node names and that
// the caller cannot see (an issue, in words that do not say whether it exists)
// and a name that two resources carry (a warning). It does not run when a read
// failed: res.fault is then the answer.
func (res *pipelineResources) check(doc *pipelinedraft.Doc, only map[string]struct{}) (issues, warnings []PipelineDraftIssue) {
	for _, node := range doc.Nodes {
		id, _ := node["id"].(string)
		if only != nil {
			if _, listed := only[id]; !listed {
				continue
			}
		}
		nodeType, _ := node["type"].(string)
		var kind, field, name, code, what string
		switch nodeType {
		case "toolkit", "mcp":
			kind, field, code, what = "toolkit", "toolkit_name", "R_TOOLKIT_NOT_FOUND", "toolkit"
			name, _ = node["toolkit_name"].(string)
		case "agent":
			kind, field, code, what = "agent", "tool", "R_AGENT_NOT_FOUND", "agent or pipeline"
			name, _ = node["tool"].(string)
		default:
			continue
		}
		if name == "" {
			continue
		}
		switch matches := res.resolve(kind, name); {
		case res.fault != nil:
			return nil, nil
		case matches == 0:
			issues = append(issues, PipelineDraftIssue{Code: code, NodeID: id, Field: field,
				Message: fmt.Sprintf("the %s %q was not found in this project", what, name), Suggestion: "Use a name from the project list, or leave the node out."})
		case matches > 1:
			warnings = append(warnings, PipelineDraftIssue{Code: "R_NAME_AMBIGUOUS", NodeID: id, Field: field,
				Message: fmt.Sprintf("%d %ss of this project are called %q; the node may run either of them. Rename one so the name is unique.", matches, what, name)})
		}
	}
	return issues, warnings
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
func (h *Handler) completeWithRepair(ctx context.Context, run *pipelineRun, res *pipelineResources, system, user string, read interpreter) (*candidate, *pipelineFailure) {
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
		if res.fault != nil {
			// A read of the project failed: that is an error of the server, not
			// a finding about the draft, so there is no repair.
			return nil, res.fault
		}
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
	missing, ambiguous := res.check(doc, only)
	issues = append(issues, missing...)
	if len(issues) > 0 {
		return nil, issues
	}
	for _, item := range ambiguous {
		report.Warnings = append(report.Warnings, pipelinedraft.Issue{Rule: item.Code, NodeID: item.NodeID, Field: item.Field, Message: item.Message})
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
