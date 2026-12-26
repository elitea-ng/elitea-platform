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
	"sort"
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
	permissionSecretsList  = "configuration.secrets.secret.list"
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
	indexes                          map[string]*nameIndex
	// secrets are the names of the secrets of the project the caller may read.
	// A caller without the list permission, or a deployment with no secret
	// reader, has none: every new {{secret.NAME}} is then refused.
	secrets map[string]struct{}
	fault   *pipelineFailure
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
		toolkitCounts: map[string]int{}, agentCounts: map[string]int{}, indexes: map[string]*nameIndex{}}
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
	if h.secrets != nil {
		held, err := h.callerHolds(ctx, projectID, permissionSecretsList)
		if err != nil {
			return nil, readFailure("the permissions of the caller could not be read", err)
		}
		if held {
			names, err := h.secrets.ReadableSecretNames(r, projectID)
			if err != nil {
				return nil, readFailure("the secrets of the project could not be listed", err)
			}
			res.secrets = make(map[string]struct{}, len(names))
			for _, name := range names {
				res.secrets[name] = struct{}{}
			}
		}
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

// secretSection is the names of the secrets a draft may refer to.
func (res *pipelineResources) secretSection() string {
	names := make([]string, 0, len(res.secrets))
	for name := range res.secrets {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > maxResourceLines {
		names = names[:maxResourceLines]
	}
	if len(names) == 0 {
		return "(no secret you may use)"
	}
	return strings.Join(names, "\n")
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

// maxLookupPages bounds the one read of all names of a kind.
const maxLookupPages = 200

// nameIndex is every name of one kind the caller may see: how many resources
// carry it, and whether one of them is a pipeline.
type nameIndex struct {
	counts    map[string]int
	pipelines map[string]bool
}

// resolve says how many resources of the kind ("toolkit" or "agent") carry the
// name and the caller may see. A name inside a complete list is counted from
// it. Otherwise the names of the kind are read ONCE for the click (index) and
// every later name is answered from that read. A failed read sets res.fault
// and answers 0; the callers must look at fault before they call 0 "not found".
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
	index := res.index(kind)
	if index == nil {
		return 0
	}
	return index.counts[name]
}

// index reads the names of a kind once and keeps them for the click.
func (res *pipelineResources) index(kind string) *nameIndex {
	if res.fault != nil {
		return nil
	}
	if cached, done := res.indexes[kind]; done {
		return cached
	}
	var index *nameIndex
	var err error
	if kind == "agent" {
		index, err = res.readAgentNames()
	} else {
		index, err = res.readToolkitNames()
	}
	if err != nil {
		res.fault = readFailure("a resource of the project could not be looked up", err)
		return nil
	}
	res.indexes[kind] = index
	return index
}

func (res *pipelineResources) readToolkitNames() (*nameIndex, error) {
	index := &nameIndex{counts: map[string]int{}, pipelines: map[string]bool{}}
	for page := 1; page <= maxLookupPages; page++ {
		rows, total, err := res.h.toolkits.ListToolkits(res.ctx, res.projectID, page, resourceScanLimit)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			index.counts[toolkitRowName(row)]++
		}
		if len(rows) < resourceScanLimit || page*resourceScanLimit >= total {
			return index, nil
		}
	}
	return nil, errors.New("the toolkit names ran past their page bound")
}

func (res *pipelineResources) readAgentNames() (*nameIndex, error) {
	index := &nameIndex{counts: map[string]int{}, pipelines: map[string]bool{}}
	for _, agentsType := range []string{"classic", "pipeline"} {
		done := false
		for page := 1; !done; page++ {
			if page > maxLookupPages {
				return nil, errors.New("the agent names ran past their page bound")
			}
			list, err := res.h.apps.List(res.ctx, applications.ListRequest{ProjectID: res.projectID, AgentsType: agentsType, Page: page, PageSize: resourceScanLimit})
			if err != nil {
				return nil, err
			}
			for _, app := range list.Rows {
				index.counts[app.Name]++
				if agentsType == "pipeline" {
					index.pipelines[app.Name] = true
				}
			}
			done = len(list.Rows) < resourceScanLimit || page*resourceScanLimit >= list.Total
		}
	}
	return index, nil
}

// check reports a toolkit, an agent or a pipeline that a node names and that
// the caller cannot see (an issue, in words that do not say whether it exists)
// and a name that two resources carry (a warning). A toolkit named by the
// tool_names of an llm node counts as a toolkit a node names. A secret the
// draft refers to for the first time must be one the caller can read. It does
// not run when a read failed: res.fault is then the answer.
func (res *pipelineResources) check(base, doc *pipelinedraft.Doc, only map[string]struct{}) (issues, warnings []PipelineDraftIssue) {
	judge := func(id, kind, field, name, code, what string) {
		switch matches := res.resolve(kind, name); {
		case res.fault != nil:
		case matches == 0:
			issues = append(issues, PipelineDraftIssue{Code: code, NodeID: id, Field: field,
				Message: fmt.Sprintf("the %s %q was not found in this project", what, name), Suggestion: "Use a name from the project list, or leave the node out."})
		case matches > 1:
			warnings = append(warnings, PipelineDraftIssue{Code: "R_NAME_AMBIGUOUS", NodeID: id, Field: field,
				Message: fmt.Sprintf("%d %ss of this project are called %q; the node may run either of them. Rename one so the name is unique.", matches, what, name)})
		}
	}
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
			if name, _ := node["toolkit_name"].(string); name != "" {
				judge(id, "toolkit", "toolkit_name", name, "R_TOOLKIT_NOT_FOUND", "toolkit")
			}
		case "agent":
			if name, _ := node["tool"].(string); name != "" {
				judge(id, "agent", "tool", name, "R_AGENT_NOT_FOUND", "agent or pipeline")
			}
		case "llm":
			aliases := make([]string, 0)
			for alias := range pipelinedraft.ToolNames(node) {
				aliases = append(aliases, alias)
			}
			sort.Strings(aliases)
			for _, alias := range aliases {
				judge(id, "toolkit", "tool_names", alias, "R_TOOLKIT_NOT_FOUND", "toolkit")
			}
		}
		if res.fault != nil {
			return nil, nil
		}
	}
	reported := map[string]struct{}{}
	for _, ref := range pipelinedraft.NewSecretRefs(base, doc) {
		if _, listed := only[ref.NodeID]; only != nil && ref.NodeID != "state" && !listed {
			continue
		}
		if _, readable := res.secrets[ref.Name]; readable {
			continue
		}
		if _, done := reported[ref.Name]; done {
			continue
		}
		reported[ref.Name] = struct{}{}
		nodeID, field := ref.NodeID, ""
		if nodeID == "state" {
			nodeID, field = "", "state"
		}
		// One answer for a secret that does not exist and one that the caller
		// may not read: the words do not say which.
		issues = append(issues, PipelineDraftIssue{Code: "R_SECRET_NOT_FOUND", NodeID: nodeID, Field: field,
			Message:    fmt.Sprintf("the secret %q is not available to you in this project", ref.Name),
			Suggestion: "Use a name from the secret list, or leave the reference out."})
	}
	return issues, warnings
}

// childKind labels a child by what the project holds under the name: a
// pipeline, also when it is beyond the bounded list, or an agent.
func (res *pipelineResources) childKind(alias string) string {
	if item, ok := res.agents[alias]; ok {
		if item.kind == "pipeline" {
			return "pipeline"
		}
		return "agent"
	}
	if !res.mayAgents || res.agentsComplete {
		return "agent"
	}
	if index := res.index("agent"); index != nil && index.pipelines[alias] {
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

// sameButForEdges says a node is the node the saved pipeline has, apart from
// the field that wires it: rewiring a node the model may not write is allowed,
// and nothing else about it.
func sameButForEdges(base *pipelinedraft.Doc, node map[string]any) bool {
	if base == nil {
		return false
	}
	before := pipelinedraft.NodeByID(base, nodeIDOf(node))
	if before == nil {
		return false
	}
	strip := func(in map[string]any) map[string]any {
		out := make(map[string]any, len(in))
		for key, value := range in {
			if key != "transition" {
				out[key] = value
			}
		}
		return out
	}
	return pipelinedraft.JSONEqual(strip(before), strip(node))
}

func nodeIDOf(node map[string]any) string {
	id, _ := node["id"].(string)
	return id
}

// refusedTypeIssues names every node of a type the model may not write. A node
// of such a type that the saved pipeline already has, and that is the same
// apart from its transition, is not written by the model.
func refusedTypeIssues(base, doc *pipelinedraft.Doc, only map[string]struct{}) []PipelineDraftIssue {
	var issues []PipelineDraftIssue
	for _, node := range doc.Nodes {
		id, _ := node["id"].(string)
		nodeType, _ := node["type"].(string)
		if only != nil {
			if _, listed := only[id]; !listed {
				continue
			}
		}
		if pipelinedraft.TypeRefusedForModel(nodeType) && !sameButForEdges(base, node) {
			issues = append(issues, PipelineDraftIssue{Code: pipelinedraft.RuleNodeNotAdded, NodeID: id, Field: "type",
				Message: "a draft cannot write a " + nodeType + " node; add it in the editor", Suggestion: "Leave the node out."})
		}
	}
	return issues
}

// finishDoc checks a document the same way for both routes. rendered is the
// text of the document: Edit passes its patched text, Build leaves it empty and
// gets the canonical text. base is the saved pipeline of an Edit, nil for Build.
func (h *Handler) finishDoc(doc, base *pipelinedraft.Doc, rendered, trigger string, appID *pipelineAppRef, res *pipelineResources, only map[string]struct{}) (*candidate, []PipelineDraftIssue) {
	issues := refusedTypeIssues(base, doc, only)
	if rendered == "" {
		var err error
		if rendered, err = doc.RenderCanonicalYAML(); err != nil {
			return nil, append(issues, PipelineDraftIssue{Code: "R_RENDER", Message: "the pipeline could not be written as YAML"})
		}
	}
	options := pipelinedraft.Options{Name: draftPlaceholderName, Trigger: trigger}
	if appID != nil {
		options.Name = appID.name
		id := appID.id
		options.ApplicationID = &id
	}
	report := pipelinedraft.Validate(options, rendered)
	issues = append(issues, reportIssues(report)...)
	missing, ambiguous := res.check(base, doc, only)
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
	id        objectids.ApplicationID
	name      string
	versionID objectids.ApplicationVersionID
	projectID string
}

// buildInterpreter reads the answer of a Build with AI click.
func (h *Handler) buildInterpreter(trigger string, res *pipelineResources) interpreter {
	return func(content string) (*candidate, []PipelineDraftIssue, string) {
		object, unreadable := modelObject(content)
		if unreadable != "" {
			return nil, nil, unreadable
		}
		if err := validatePipelineDefinition(object); err != nil {
			var unavailable *SchemaUnavailableError
			if errors.As(err, &unavailable) {
				// The schema could not be read: that is the server's, not a
				// finding about the draft, so there is no repair.
				res.fault = &pipelineFailure{status: http.StatusInternalServerError, code: PipelineSchemaUnavailableCode,
					message: "the pipeline schema is not available, so the draft could not be checked", cause: err}
				return nil, nil, ""
			}
			return nil, []PipelineDraftIssue{{Code: "R_SCHEMA", Message: err.Error()}}, ""
		}
		doc, err := pipelinedraft.FromDefinition(object, trigger)
		if err != nil {
			return nil, []PipelineDraftIssue{{Code: "R_SCHEMA", Message: err.Error()}}, ""
		}
		cand, issues := h.finishDoc(doc, nil, "", trigger, nil, res, nil)
		return cand, issues, ""
	}
}

func pipelineProject(r *http.Request) string { return chi.URLParam(r, "projectID") }

// answerHoldsCredential looks for credential material in a model answer: in
// its text, and in every field of its object. A state variable is scanned as a
// pair, its name with its default value, because the name is what says that a
// value is a password: `db_password: {value: ...}` holds one, and `password:
// str` (a type name, no value) does not.
func answerHoldsCredential(content string) bool {
	if _, found := credentialscan.ContainsCredentialMaterial(content); found {
		return true
	}
	object, unreadable := modelObject(content)
	if unreadable != "" {
		return false
	}
	state := object["state"]
	delete(object, "state")
	if _, found := credentialscan.ContainsCredentialMaterial(object); found {
		return true
	}
	if declared, ok := state.(map[string]any); ok {
		for name, declaration := range declared {
			if declarationHoldsCredential(name, declaration) {
				return true
			}
		}
	}
	operations, _ := object["operations"].([]any)
	for _, raw := range operations {
		op, _ := raw.(map[string]any)
		if kind, _ := op["op"].(string); kind != "set_state" {
			continue
		}
		name, _ := op["name"].(string)
		if declarationHoldsCredential(name, op["declaration"]) {
			return true
		}
	}
	return false
}

// declarationHoldsCredential scans the name of a state variable with the
// default value of its declaration. A declaration with no value is a type.
func declarationHoldsCredential(name string, declaration any) bool {
	var value any
	switch typed := declaration.(type) {
	case map[string]any:
		value = typed["value"]
	default:
		return false
	}
	if value == nil || name == "" {
		return false
	}
	if text, ok := value.(string); ok && strings.TrimSpace(text) == "" {
		return false
	}
	_, found := credentialscan.ContainsCredentialMaterial(map[string]any{name: value})
	return found
}
