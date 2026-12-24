package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	skillsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/entitydiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agenttype"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/entitylimits"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	builderMaxSessionPlaybooks = 4096
	builderMaxStarters         = 4
)

var (
	agentAppLevelFields = map[string]struct{}{
		"name":        {},
		"description": {},
	}
	agentVersionLevelFields = map[string]struct{}{
		"instructions":          {},
		"llm_settings":          {},
		"variables":             {},
		"conversation_starters": {},
		"welcome_message":       {},
		"pipeline_settings":     {},
		"tags":                  {},
		"meta":                  {},
		"agent_type":            {},
		"notes":                 {},
	}
	skillAppLevelFields = map[string]struct{}{
		"name":        {},
		"description": {},
	}
	skillVersionLevelFields = map[string]struct{}{
		"instructions": {},
		"tags":         {},
		"meta":         {},
		"run_settings": {},
	}
	projectContextAllowedFields = map[string]struct{}{
		"content":                {},
		"enabled":                {},
		"activation_description": {},
	}
)

type builderOperationEntry struct {
	ID          string
	Summary     string
	Permission  string
	Destructive bool
}

var builderAdvancedOperations = []builderOperationEntry{
	{ID: "post_elitea_core_tools", Summary: "Create a toolkit", Permission: "models.applications.tool.create"},
	{ID: "put_elitea_core_tool", Summary: "Update a toolkit", Permission: "models.applications.tool.patch"},
	{ID: "patch_elitea_core_application_relation", Summary: "Link or unlink child agent version", Permission: "models.applications.application_relation.patch"},
	{ID: "patch_elitea_core_skill", Summary: "Link or unlink skill version", Permission: "models.applications.skills.update"},
	{ID: "post_configurations_configurations", Summary: "Create a non-secret configuration", Permission: "configurations.configurations.create"},
	{ID: "put_configurations_configuration", Summary: "Update a non-secret configuration", Permission: "configurations.configurations.edit"},
	{ID: "delete_prompt_lib_project-context", Summary: "Delete project context", Permission: "models.project_context.edit", Destructive: true},
}

type builderSessionTracker struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

func (t *builderSessionTracker) markSeenOnce(sessionKey string) bool {
	if sessionKey == "" {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seen == nil {
		t.seen = make(map[string]struct{})
	}
	if _, ok := t.seen[sessionKey]; ok {
		return false
	}
	if len(t.seen) >= builderMaxSessionPlaybooks {
		clear(t.seen)
	}
	t.seen[sessionKey] = struct{}{}
	return true
}

// WithBuilderChangesetStore configures a custom BuilderChangesetStore (used by tests).
func WithBuilderChangesetStore(store BuilderChangesetStore) Option {
	return func(h *Handler) {
		if store != nil {
			h.builderChangesets = store
		}
	}
}

// WithPipelineDraftStore configures a custom PipelineDraftStore (used by tests).
func WithPipelineDraftStore(store PipelineDraftStore) Option {
	return func(h *Handler) {
		if store != nil {
			h.pipelineDrafts = store
		}
	}
}

// WithBuilderAuditRecorder configures the audit event recorder for builder_apply.
func WithBuilderAuditRecorder(rec audit.Recorder) Option {
	return func(h *Handler) {
		if rec != nil {
			h.builderAudit = rec
		}
	}
}

var (
	builderSchemasOnce sync.Once
	builderSchemas     map[internalBuilderOperation]*jsonschema.Schema
	builderSchemasErr  error
)

func compiledBuilderSchema(op internalBuilderOperation) (*jsonschema.Schema, error) {
	builderSchemasOnce.Do(func() {
		builderSchemas = make(map[internalBuilderOperation]*jsonschema.Schema)
		for _, tool := range append(internalBuilderTools(), internalApplicationBuilderTools()...) {
			schemaBytes, err := json.Marshal(tool.InputSchema)
			if err != nil {
				builderSchemasErr = err
				return
			}
			var doc any
			if err := json.Unmarshal(schemaBytes, &doc); err != nil {
				builderSchemasErr = err
				return
			}
			compiler := jsonschema.NewCompiler()
			urn := "urn:elitea:builder:" + string(tool.internalBuilderOperation)
			if err := compiler.AddResource(urn, doc); err != nil {
				builderSchemasErr = err
				return
			}
			compiled, err := compiler.Compile(urn)
			if err != nil {
				builderSchemasErr = err
				return
			}
			builderSchemas[tool.internalBuilderOperation] = compiled
		}
	})
	if builderSchemasErr != nil {
		return nil, builderSchemasErr
	}
	schema, ok := builderSchemas[op]
	if !ok {
		return nil, errors.New("unknown internal builder operation")
	}
	return schema, nil
}

func validateBuilderArguments(op internalBuilderOperation, projectID objectids.ProjectID, arguments map[string]any) error {
	schema, err := compiledBuilderSchema(op)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(arguments)
	if err != nil {
		return err
	}
	normalized := map[string]any{}
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return err
	}
	normalized["project_id"] = float64(projectID)
	return schema.Validate(normalized)
}

func (h *Handler) callInternalBuilderTool(r *http.Request, projectID objectids.ProjectID, target Tool, arguments map[string]any) map[string]any {
	if arguments == nil {
		arguments = make(map[string]any)
	}
	if supplied, present := arguments["project_id"]; present {
		text := scalarArgument(supplied)
		parsed, err := objectids.ParseProjectID(text)
		if err != nil || parsed <= 0 {
			return errorResult("project_id must be a positive integer; nothing was executed")
		}
		if parsed != projectID {
			return errorResult("project_id must match the project in this MCP endpoint; nothing was executed")
		}
	}
	arguments["project_id"] = json.Number(strconv.FormatInt(projectID.Int64(), 10))

	if err := validateBuilderArguments(target.internalBuilderOperation, projectID, arguments); err != nil {
		return errorResult("builder arguments do not match the published schema; nothing was executed")
	}

	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return errorResult("using internal MCP tool '" + target.Name + "' requires an authenticated caller; nothing was executed")
	}
	if h.permissions == nil {
		return errorResult("this deployment cannot authorize using internal MCP tool '" + target.Name + "', so nothing was executed")
	}
	resolution, err := h.permissions.ResolvePermissions(
		r.Context(), user, runPermissionMode, strconv.FormatInt(projectID.Int64(), 10),
	)
	if err != nil {
		return errorResult("your permissions for this project could not be resolved, so nothing was executed")
	}
	if resolution.UserID <= 0 {
		return errorResult("your user identity could not be resolved, so nothing was executed")
	}

	execution, err := h.executeBuilderOperation(r, projectID, resolution.UserID, resolution.Permissions, target.internalBuilderOperation, arguments)
	if err != nil {
		return errorResult("the internal builder operation failed; nothing else was disclosed")
	}
	text := strings.TrimSpace(string(execution.body))
	if execution.status == http.StatusNoContent && text == "" {
		text = "{}"
	}
	if execution.status >= http.StatusInternalServerError || !json.Valid([]byte(text)) {
		return errorResult("the internal builder operation failed; nothing else was disclosed")
	}
	if execution.status < http.StatusOK || execution.status >= http.StatusMultipleChoices {
		return errorResult(text)
	}
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}
}

func (h *Handler) executeBuilderOperation(
	r *http.Request,
	projectID objectids.ProjectID,
	actorID int64,
	actorPermissions []string,
	op internalBuilderOperation,
	args map[string]any,
) (internalApplicationExecution, error) {
	ctx := r.Context()
	switch op {
	case internalBuilderFind:
		return h.executeBuilderFind(r, projectID, actorID, actorPermissions, args)
	case internalBuilderRead:
		return h.executeBuilderRead(ctx, projectID, actorID, actorPermissions, args)
	case internalBuilderPropose:
		return h.executeBuilderPropose(ctx, projectID, actorID, actorPermissions, args)
	case internalBuilderApply:
		return h.executeBuilderApply(r, projectID, actorID, args)
	case internalBuilderRef:
		if len(actorPermissions) == 0 {
			return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient project permissions for builder_ref"})
		}
		return h.executeBuilderRef(args)
	case internalBuilderGetPipelineDocs:
		return h.executeGetPipelineDocs(actorPermissions, args)
	case internalBuilderReferenceAlias:
		if topic, _ := args["topic"].(string); strings.TrimSpace(topic) == "" {
			args["topic"] = "overview"
		}
		return h.executeGetPipelineDocs(actorPermissions, args)
	case internalBuilderDraftPipelineInit:
		return h.executeDraftPipelineInit(ctx, projectID, actorID, actorPermissions, args)
	case internalBuilderAddOrUpdateNodes:
		return h.executeAddOrUpdateNodes(ctx, projectID, actorID, actorPermissions, args)
	case internalBuilderConnectEdges:
		return h.executeConnectEdges(ctx, projectID, actorID, actorPermissions, args)
	case internalBuilderValidatePipelineYAML:
		return h.executeValidatePipelineYAML(ctx, projectID, actorID, actorPermissions, args)
	case internalBuilderSavePipeline:
		return h.executeSavePipeline(ctx, projectID, actorID, actorPermissions, args)
	case internalBuilderRunPipeline:
		return h.executeRunPipeline(r, projectID, actorID, actorPermissions, args)
	default:
		return internalNotificationBadRequest("unknown builder operation")
	}
}

func (h *Handler) hasPermissionsForActor(ctx context.Context, projectID objectids.ProjectID, actorID int64, required ...string) (bool, error) {
	if len(required) == 0 {
		return true, nil
	}
	if h.permissions == nil {
		return false, errors.New("permission resolver unavailable")
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		user = auth.User{ID: strconv.FormatInt(actorID, 10), UserID: strconv.FormatInt(actorID, 10)}
	}
	res, err := h.permissions.ResolvePermissions(ctx, user, runPermissionMode, strconv.FormatInt(projectID.Int64(), 10))
	if err != nil {
		return false, err
	}
	return hasAllPermissions(res.Permissions, required...), nil
}

func hasAllPermissions(held []string, required ...string) bool {
	for _, req := range required {
		if req == "" {
			continue
		}
		if !slices.Contains(held, req) {
			return false
		}
	}
	return true
}

func supportsBuilderMutation(entityType, op string) bool {
	switch entityType {
	case "agent", "pipeline", "skill", "project_context":
		return op == "create" || op == "update" || op == "delete"
	case "operation":
		return op == "call"
	default:
		return false
	}
}

func builderEntityPermissions(entityType, op string, after map[string]any, operationID string) []string {
	if entityType == "operation" {
		if p := lookupAdvancedOperationPermission(operationID); p != "" {
			return []string{p}
		}
		return nil
	}
	primary := builderEntityPermission(entityType, op)
	if primary == "" {
		return nil
	}
	perms := []string{primary}
	if (entityType == "agent" || entityType == "pipeline") && op == "update" && after != nil {
		if _, hasName := after["name"]; hasName {
			perms = append(perms, "models.applications.application.update")
		} else if _, hasDesc := after["description"]; hasDesc {
			perms = append(perms, "models.applications.application.update")
		}
	}
	return perms
}

func builderApplicationUpdateNeedsAppWrite(before, after map[string]any) bool {
	for k := range agentAppLevelFields {
		if aVal, ok := after[k]; ok && fmt.Sprint(aVal) != fmt.Sprint(before[k]) {
			return true
		}
	}
	return false
}

func builderEntityPermission(entityType, op string) string {
	switch entityType {
	case "agent", "pipeline":
		switch op {
		case "find", "list":
			return "models.applications.applications.list"
		case "read":
			return "models.applications.application.details"
		case "create":
			return "models.applications.applications.create"
		case "update":
			return "models.applications.version.update"
		case "delete":
			return "models.applications.applications.delete"
		}
	case "skill":
		switch op {
		case "find", "list":
			return "models.applications.skills.list"
		case "read":
			return "models.applications.skills.details"
		case "create":
			return "models.applications.skills.create"
		case "update":
			return "models.applications.skills.update"
		case "delete":
			return "models.applications.skills.delete"
		}
	case "project_context":
		switch op {
		case "find", "list", "read":
			return "models.project_context.view"
		case "create", "update", "delete":
			return "models.project_context.edit"
		}
	case "toolkit":
		switch op {
		case "find", "list", "read":
			return "models.applications.tool.details"
		case "create":
			return "models.applications.tool.create"
		case "update":
			return "models.applications.tool.patch"
		case "delete":
			return "models.applications.tool.delete"
		}
	case "configuration", "model":
		switch op {
		case "find", "list", "read":
			return "configurations.configurations.list"
		case "create":
			return "configurations.configurations.create"
		case "update":
			return "configurations.configurations.edit"
		case "delete":
			return "configurations.configurations.delete"
		}
	case "operation":
		if op == "find" || op == "read" {
			return "models.applications.applications.list"
		}
	}
	return ""
}

func (h *Handler) executeBuilderFind(r *http.Request, projectID objectids.ProjectID, actorID int64, actorPermissions []string, args map[string]any) (internalApplicationExecution, error) {
	ctx := r.Context()
	entityType, _ := args["entity_type"].(string)
	if !slices.Contains(builderEntityTypes, entityType) {
		return internalNotificationBadRequest("invalid entity_type")
	}
	limit := maxBuilderFindLimit
	if v, ok := integerArg(args["limit"]); ok {
		if v < 1 || v > maxBuilderFindLimit {
			return internalNotificationBadRequest("limit must be between 1 and 10")
		}
		limit = int(v)
	}
	queryText, _ := args["query"].(string)
	queryText = strings.TrimSpace(queryText)

	if !hasAllPermissions(actorPermissions, builderEntityPermission(entityType, "find")) {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions for entity_type"})
	}

	var candidates []map[string]any
	var findErr error
	switch entityType {
	case "agent", "pipeline":
		candidates, findErr = h.findApplications(ctx, projectID, actorID, entityType, queryText, limit)
	case "skill":
		candidates, findErr = h.findSkills(ctx, projectID, actorID, queryText, limit)
	case "project_context":
		candidates, findErr = h.findProjectContext(ctx, projectID, actorID)
	case "toolkit":
		candidates, findErr = h.findToolkits(ctx, projectID, actorID, queryText, limit)
	case "configuration":
		candidates, findErr = h.findConfigurations(ctx, projectID, actorID, queryText, limit)
	case "model":
		candidates, findErr = h.findModels(ctx, projectID, actorID, queryText, limit)
	case "operation":
		candidates = findBuilderOperations(queryText, limit)
	}
	if findErr != nil {
		return internalApplicationExecution{}, findErr
	}
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	result := map[string]any{
		"entity_type": entityType,
		"count":       len(candidates),
		"candidates":  RedactSecretFields(candidates),
	}
	sessionID := r.Header.Get("Mcp-Session-Id")
	if sessionID == "" {
		if claims, ok := InternalOBOClaimsFromContext(ctx); ok {
			sessionID = claims.Ctx
		} else {
			sessionID = fmt.Sprintf("user:%d:proj:%d", actorID, projectID)
		}
	}
	if h.builderSessions.markSeenOnce(sessionID) {
		if overview, _, ok := lookupBuilderRef("overview"); ok {
			result["playbook"] = overview.Body
		}
	}
	return jsonExecution(http.StatusOK, result)
}

func (h *Handler) findApplications(ctx context.Context, projectID objectids.ProjectID, actorID int64, entityType, query string, limit int) ([]map[string]any, error) {
	return h.findApplicationsPage(ctx, projectID, actorID, entityType, query, limit, 0, false)
}

func (h *Handler) findApplicationsPage(ctx context.Context, projectID objectids.ProjectID, actorID int64, entityType, query string, limit, offset int, failOnHTTP bool) ([]map[string]any, error) {
	if h.internalApplications == nil {
		return nil, errors.New("internal application executor unavailable")
	}
	agentsType := "classic"
	if entityType == "pipeline" {
		agentsType = "pipeline"
	}
	execArgs := map[string]any{
		"agents_type": agentsType,
		"limit":       limit,
	}
	if offset > 0 {
		execArgs["offset"] = offset
	}
	if query != "" {
		execArgs["query"] = query
	}
	res, err := h.internalApplications.Execute(ctx, projectID, actorID, internalListApplications, execArgs)
	if err != nil {
		return nil, err
	}
	if res.status >= http.StatusBadRequest {
		if failOnHTTP {
			return nil, fmt.Errorf("internal list applications failed with status %d", res.status)
		}
		return []map[string]any{}, nil
	}
	rows := extractRowList(res.body)
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		item := map[string]any{
			"id":          row["id"],
			"entity_type": entityType,
			"name":        row["name"],
			"description": row["description"],
		}
		if vid := row["default_version_id"]; vid != nil {
			item["version_id"] = vid
		}
		out = append(out, item)
	}
	return out, nil
}

func (h *Handler) findSkills(ctx context.Context, projectID objectids.ProjectID, actorID int64, query string, limit int) ([]map[string]any, error) {
	if h.internalSkills == nil {
		return nil, errors.New("internal skill executor unavailable")
	}
	execArgs := map[string]any{"limit": limit}
	if query != "" {
		execArgs["query"] = query
	}
	res, err := h.internalSkills.Execute(ctx, projectID, actorID, internalListSkills, execArgs)
	if err != nil {
		return nil, err
	}
	if res.status >= http.StatusBadRequest {
		return []map[string]any{}, nil
	}
	rows := extractRowList(res.body)
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, map[string]any{
			"id":          row["id"],
			"entity_type": "skill",
			"name":        row["name"],
			"description": row["description"],
		})
	}
	return out, nil
}

func (h *Handler) findProjectContext(ctx context.Context, projectID objectids.ProjectID, actorID int64) ([]map[string]any, error) {
	if h.internalProjectContext == nil {
		return nil, errors.New("internal project context executor unavailable")
	}
	res, err := h.internalProjectContext.Execute(ctx, projectID, actorID, internalGetProjectContext, map[string]any{})
	if err != nil {
		return nil, err
	}
	if res.status >= http.StatusBadRequest {
		return []map[string]any{}, nil
	}
	var payload map[string]any
	if json.Unmarshal(res.body, &payload) != nil {
		return []map[string]any{}, nil
	}
	return []map[string]any{{
		"entity_type":            "project_context",
		"enabled":                payload["enabled"],
		"activation_description": payload["activation_description"],
	}}, nil
}

func (h *Handler) findToolkits(ctx context.Context, projectID objectids.ProjectID, actorID int64, query string, limit int) ([]map[string]any, error) {
	return h.findToolkitsPage(ctx, projectID, actorID, query, limit, 0, false)
}

func (h *Handler) findToolkitsPage(ctx context.Context, projectID objectids.ProjectID, actorID int64, query string, limit, offset int, failOnErr bool) ([]map[string]any, error) {
	var lastErr error
	if h.pool != nil && offset == 0 {
		actor := strconv.FormatInt(actorID, 10)
		searchCtx := auth.ContextWithUser(ctx, auth.User{ID: actor, UserID: actor})
		values := url.Values{}
		values.Set("entities", "toolkit")
		values.Set("toolkit_limit", strconv.Itoa(limit))
		if query != "" {
			values.Set("query", query)
		}
		resp, err := entitydiscovery.New(h.pool).SearchOptions(searchCtx, strconv.FormatInt(projectID.Int64(), 10), values)
		if err == nil {
			items := compactDiscoveryItems(resp, "toolkit", "toolkits", limit)
			if len(items) > 0 || h.internalToolkits == nil {
				return items, nil
			}
		} else {
			lastErr = err
		}
	}
	if h.internalToolkits != nil {
		if pgExec, ok := h.internalToolkits.(*handlerInternalToolkitExecutor); ok && pgExec.handler != nil {
			actor := strconv.FormatInt(actorID, 10)
			listCtx := auth.ContextWithUser(ctx, auth.User{ID: actor, UserID: actor})
			q := url.Values{}
			q.Set("limit", strconv.Itoa(limit))
			if offset > 0 {
				q.Set("offset", strconv.Itoa(offset))
			}
			if query != "" {
				q.Set("query", query)
			}
			res, err := invokeInternalHandler(listCtx, http.MethodGet, q, nil, map[string]string{"projectID": strconv.FormatInt(projectID.Int64(), 10)}, pgExec.handler.List)
			if err != nil {
				if failOnErr {
					return nil, err
				}
				return []map[string]any{}, nil
			}
			if res.status >= http.StatusBadRequest {
				if failOnErr {
					return nil, fmt.Errorf("internal list toolkits failed with status %d", res.status)
				}
				return []map[string]any{}, nil
			}
			rows := extractRowList(res.body)
			out := make([]map[string]any, 0, len(rows))
			for _, row := range rows {
				out = append(out, map[string]any{
					"id":          row["id"],
					"entity_type": "toolkit",
					"name":        row["name"],
					"type":        row["type"],
				})
			}
			return out, nil
		}
		execArgs := map[string]any{
			"limit": limit,
		}
		if offset > 0 {
			execArgs["offset"] = offset
		}
		res, err := h.internalToolkits.Execute(ctx, projectID, actorID, internalListToolkits, execArgs)
		if err != nil {
			if failOnErr {
				return nil, err
			}
			return []map[string]any{}, nil
		}
		if res.status >= http.StatusBadRequest {
			if failOnErr {
				return nil, fmt.Errorf("internal list toolkits failed with status %d", res.status)
			}
			return []map[string]any{}, nil
		}
		rows := extractRowList(res.body)
		out := make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			out = append(out, map[string]any{
				"id":          row["id"],
				"entity_type": "toolkit",
				"name":        row["name"],
				"type":        row["type"],
			})
		}
		return out, nil
	}
	if failOnErr && lastErr != nil {
		return nil, lastErr
	}
	return []map[string]any{}, nil
}

func (h *Handler) findConfigurations(ctx context.Context, projectID objectids.ProjectID, actorID int64, query string, limit int) ([]map[string]any, error) {
	if h.internalConfigurations == nil {
		return nil, errors.New("internal configuration executor unavailable")
	}
	execArgs := map[string]any{"limit": limit}
	if query != "" {
		execArgs["query"] = query
	}
	res, err := h.internalConfigurations.Execute(ctx, projectID, actorID, internalListConfigurations, execArgs)
	if err != nil {
		return nil, err
	}
	if res.status >= http.StatusBadRequest {
		return []map[string]any{}, nil
	}
	rows := extractRowList(res.body)
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, map[string]any{
			"id":          row["id"],
			"entity_type": "configuration",
			"name":        row["alita_title"],
			"type":        row["type"],
		})
	}
	return out, nil
}

func (h *Handler) findModels(ctx context.Context, projectID objectids.ProjectID, actorID int64, query string, limit int) ([]map[string]any, error) {
	// Models live under llm/model configurations in configurations store.
	if h.internalConfigurations != nil {
		execArgs := map[string]any{
			"section": []any{"llm"},
			"limit":   limit,
		}
		if query != "" {
			execArgs["query"] = query
		}
		res, err := h.internalConfigurations.Execute(ctx, projectID, actorID, internalListConfigurations, execArgs)
		if err == nil && res.status < http.StatusBadRequest {
			rows := extractRowList(res.body)
			out := make([]map[string]any, 0, len(rows))
			for _, row := range rows {
				out = append(out, map[string]any{
					"id":          row["id"],
					"entity_type": "model",
					"name":        row["alita_title"],
					"type":        row["type"],
				})
			}
			return out, nil
		}
	}
	return []map[string]any{}, nil
}

func findBuilderOperations(query string, limit int) []map[string]any {
	lowerQuery := strings.ToLower(query)
	out := make([]map[string]any, 0, len(builderAdvancedOperations))
	for _, op := range builderAdvancedOperations {
		if lowerQuery != "" && !strings.Contains(strings.ToLower(op.ID), lowerQuery) && !strings.Contains(strings.ToLower(op.Summary), lowerQuery) {
			continue
		}
		out = append(out, map[string]any{
			"entity_type": "operation",
			"id":          op.ID,
			"name":        op.ID,
			"description": op.Summary,
			"destructive": op.Destructive,
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (h *Handler) executeBuilderRead(ctx context.Context, projectID objectids.ProjectID, actorID int64, actorPermissions []string, args map[string]any) (internalApplicationExecution, error) {
	entityType, _ := args["entity_type"].(string)
	if !slices.Contains(builderEntityTypes, entityType) {
		return internalNotificationBadRequest("invalid entity_type")
	}
	if !hasAllPermissions(actorPermissions, builderEntityPermission(entityType, "read")) {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions to read entity"})
	}
	entityID, _ := integerArg(args["entity_id"])
	versionID, _ := integerArg(args["version_id"])
	opName, _ := args["operation_id"].(string)
	filePath, _ := args["file_path"].(string)
	if filePath != "" && entityType != "skill" {
		return internalNotificationBadRequest("file_path is only supported when entity_type is skill")
	}

	snapshot, status, err := h.readBuilderState(ctx, projectID, actorID, entityType, entityID, objectids.ApplicationVersionIDFromInt64(versionID), opName)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	if status != http.StatusOK {
		return jsonExecution(status, snapshot.ErrorBody)
	}
	resp := map[string]any{
		"entity_type": entityType,
		"state":       RedactSecretFields(snapshot.State),
		"revision":    snapshot.Revision,
	}
	if snapshot.EntityID != nil {
		resp["entity_id"] = *snapshot.EntityID
	}
	if snapshot.VersionID != nil {
		resp["version_id"] = *snapshot.VersionID
	}
	if snapshot.RawSHA != "" {
		resp["raw_sha"] = snapshot.RawSHA
	}
	if opName != "" {
		resp["operation_id"] = opName
	}
	if filePath != "" {
		if h.internalSkills == nil {
			return internalApplicationExecution{}, errors.New("internal skill executor unavailable")
		}
		fileArgs := map[string]any{
			"skill_id": entityID,
			"path":     filePath,
		}
		if snapshot.VersionID != nil && *snapshot.VersionID > 0 {
			fileArgs["version_id"] = snapshot.VersionID.Int64()
		}
		fileRes, fileErr := h.internalSkills.Execute(ctx, projectID, actorID, internalGetSkillFile, fileArgs)
		if fileErr != nil {
			return internalApplicationExecution{}, fileErr
		}
		if fileRes.status >= http.StatusBadRequest {
			return fileRes, nil
		}
		var fileBody map[string]any
		if err := json.Unmarshal(fileRes.body, &fileBody); err == nil {
			resp["file"] = fileBody
		}
	}
	return jsonExecution(http.StatusOK, resp)
}

type builderStateSnapshot struct {
	EntityID      *int64
	VersionID     *objectids.ApplicationVersionID
	VersionStatus string
	State         map[string]any
	Revision      string
	RawSHA        string
	ErrorBody     map[string]any
}

func (h *Handler) readBuilderState(
	ctx context.Context,
	projectID objectids.ProjectID, actorID int64,
	entityType string,
	entityID int64, versionID objectids.ApplicationVersionID,
	operationID string,
) (builderStateSnapshot, int, error) {
	switch entityType {
	case "agent", "pipeline":
		if entityID <= 0 {
			return builderStateSnapshot{ErrorBody: map[string]any{"error": "entity_id is required"}}, http.StatusBadRequest, nil
		}
		if h.internalApplications == nil {
			return builderStateSnapshot{}, 0, errors.New("internal application executor unavailable")
		}
		res, err := h.internalApplications.Execute(ctx, projectID, actorID, internalGetApplication, map[string]any{
			"application_id": entityID,
		})
		if err != nil {
			return builderStateSnapshot{}, 0, err
		}
		if res.status >= http.StatusBadRequest {
			return builderStateSnapshot{ErrorBody: decodeErrorMap(res.body)}, res.status, nil
		}
		var appMap map[string]any
		if err := json.Unmarshal(res.body, &appMap); err != nil {
			return builderStateSnapshot{}, 0, err
		}
		verMap, _ := appMap["version_details"].(map[string]any)
		resolvedVerID := versionID
		if resolvedVerID <= 0 && verMap != nil {
			if vid, ok := integerArg(verMap["id"]); ok {
				resolvedVerID = objectids.ApplicationVersionIDFromInt64(vid)
			}
		} else if versionID > 0 && verMap != nil {
			if vid, ok := integerArg(verMap["id"]); !ok || vid != versionID.Int64() {
				verRes, err := h.internalApplications.Execute(ctx, projectID, actorID, internalGetVersion, map[string]any{
					"application_id": entityID,
					"version_id":     versionID.Int64(),
				})
				if err != nil {
					return builderStateSnapshot{}, 0, err
				}
				if verRes.status >= http.StatusBadRequest {
					return builderStateSnapshot{ErrorBody: decodeErrorMap(verRes.body)}, verRes.status, nil
				}
				_ = json.Unmarshal(verRes.body, &verMap)
			}
		}
		state := map[string]any{
			"name":        appMap["name"],
			"description": appMap["description"],
		}
		var rawSHA string
		if verMap != nil {
			for k := range agentVersionLevelFields {
				if v, ok := verMap[k]; ok {
					state[k] = v
				}
			}
			if sha, ok := verMap["instructions_sha256"].(string); ok {
				rawSHA = sha
			} else if instr, ok := verMap["instructions"].(string); ok {
				rawSHA = instructionsSHA256(instr)
			}
		}
		rev, err := canonicalRevisionSHA256(RedactSecretFields(state))
		if err != nil {
			return builderStateSnapshot{}, 0, err
		}
		var vidPtr *objectids.ApplicationVersionID
		if resolvedVerID > 0 {
			vidPtr = &resolvedVerID
		}
		eid := entityID
		return builderStateSnapshot{EntityID: &eid, VersionID: vidPtr, State: state, Revision: rev, RawSHA: rawSHA}, http.StatusOK, nil

	case "skill":
		if entityID <= 0 {
			return builderStateSnapshot{ErrorBody: map[string]any{"error": "entity_id is required"}}, http.StatusBadRequest, nil
		}
		if h.internalSkills == nil {
			return builderStateSnapshot{}, 0, errors.New("internal skill executor unavailable")
		}
		readArgs := map[string]any{"skill_id": entityID}
		if versionID > 0 {
			readArgs["version_id"] = versionID.Int64()
		}
		res, err := h.internalSkills.Execute(ctx, projectID, actorID, internalGetSkill, readArgs)
		if err != nil {
			return builderStateSnapshot{}, 0, err
		}
		if res.status >= http.StatusBadRequest {
			return builderStateSnapshot{ErrorBody: decodeErrorMap(res.body)}, res.status, nil
		}
		var skillMap map[string]any
		if err := json.Unmarshal(res.body, &skillMap); err != nil {
			return builderStateSnapshot{}, 0, err
		}
		state := map[string]any{
			"name":        skillMap["name"],
			"description": skillMap["description"],
		}
		resolvedVerID := versionID
		verMap, _ := skillMap["version_details"].(map[string]any)
		if verMap != nil {
			for k := range skillVersionLevelFields {
				if v, present := verMap[k]; present {
					state[k] = v
				}
			}
			if resolvedVerID <= 0 {
				if vid, ok := parsePositiveIDArg(verMap["id"]); ok {
					resolvedVerID = objectids.ApplicationVersionIDFromInt64(vid)
				}
			}
		}
		if _, ok := state["instructions"]; !ok {
			if v, present := skillMap["instructions"]; present {
				state["instructions"] = v
			}
		}
		if _, ok := state["tags"]; !ok {
			if v, present := skillMap["tags"]; present {
				state["tags"] = v
			}
		}
		if resolvedVerID <= 0 {
			if vid, ok := parsePositiveIDArg(skillMap["version_id"]); ok {
				resolvedVerID = objectids.ApplicationVersionIDFromInt64(vid)
			} else if vid, ok := parsePositiveIDArg(skillMap["default_version_id"]); ok {
				resolvedVerID = objectids.ApplicationVersionIDFromInt64(vid)
			}
		}
		verStatus := ""
		if verMap != nil {
			verStatus, _ = verMap["status"].(string)
		}
		manifestSHA := ""
		if verMap != nil {
			manifestSHA, _ = verMap["manifest_sha256"].(string)
		}
		fileEntries := []skillsapi.SkillFileEntry{}
		if resolvedVerID > 0 {
			filesRes, filesErr := h.internalSkills.Execute(ctx, projectID, actorID, internalListSkillFiles, map[string]any{
				"skill_id":   entityID,
				"version_id": resolvedVerID.Int64(),
			})
			if filesErr != nil {
				return builderStateSnapshot{}, 0, filesErr
			}
			if filesRes.status != http.StatusOK {
				return builderStateSnapshot{ErrorBody: decodeErrorMap(filesRes.body)}, filesRes.status, nil
			}
			var filesBody map[string]any
			if err := json.Unmarshal(filesRes.body, &filesBody); err != nil {
				return builderStateSnapshot{}, 0, err
			}
			if _, hasFiles := filesBody["files"]; hasFiles {
				fileEntries = skillFileEntriesFromState(filesBody)
				if m, ok := filesBody["manifest_sha256"].(string); ok {
					manifestSHA = m
				} else if len(fileEntries) > 0 {
					manifestSHA = skillsapi.ComputeManifestSHA256(fileEntries)
				}
			} else if verMap != nil {
				fileEntries = skillFileEntriesFromState(verMap)
			}
		}
		sortSkillFileEntries(fileEntries)
		if manifestSHA == "" && len(fileEntries) > 0 {
			manifestSHA = skillsapi.ComputeManifestSHA256(fileEntries)
		}
		state["files"] = compactSkillFileList(fileEntries)
		if manifestSHA != "" {
			state["manifest_sha256"] = manifestSHA
		}
		rev, err := canonicalRevisionSHA256(RedactSecretFields(state))
		if err != nil {
			return builderStateSnapshot{}, 0, err
		}
		var vidPtr *objectids.ApplicationVersionID
		if resolvedVerID > 0 {
			vidPtr = &resolvedVerID
		}
		eid := entityID
		return builderStateSnapshot{
			EntityID:      &eid,
			VersionID:     vidPtr,
			VersionStatus: verStatus,
			State:         state,
			Revision:      rev,
			RawSHA:        manifestSHA,
		}, http.StatusOK, nil

	case "project_context":
		if h.internalProjectContext == nil {
			return builderStateSnapshot{}, 0, errors.New("internal project context executor unavailable")
		}
		res, err := h.internalProjectContext.Execute(ctx, projectID, actorID, internalGetProjectContext, map[string]any{})
		if err != nil {
			return builderStateSnapshot{}, 0, err
		}
		if res.status >= http.StatusBadRequest {
			return builderStateSnapshot{ErrorBody: decodeErrorMap(res.body)}, res.status, nil
		}
		var pcMap map[string]any
		if err := json.Unmarshal(res.body, &pcMap); err != nil {
			return builderStateSnapshot{}, 0, err
		}
		state := map[string]any{}
		for k := range projectContextAllowedFields {
			if v, ok := pcMap[k]; ok {
				state[k] = v
			}
		}
		rev, err := canonicalRevisionSHA256(state)
		if err != nil {
			return builderStateSnapshot{}, 0, err
		}
		return builderStateSnapshot{State: state, Revision: rev}, http.StatusOK, nil

	case "toolkit":
		if entityID <= 0 {
			return builderStateSnapshot{ErrorBody: map[string]any{"error": "entity_id is required"}}, http.StatusBadRequest, nil
		}
		if h.internalToolkits == nil {
			return builderStateSnapshot{}, 0, errors.New("internal toolkit executor unavailable")
		}
		res, err := h.internalToolkits.Execute(ctx, projectID, actorID, internalAvailableTools, map[string]any{"toolkit_id": entityID})
		if err != nil {
			return builderStateSnapshot{}, 0, err
		}
		if res.status >= http.StatusBadRequest {
			return builderStateSnapshot{ErrorBody: decodeErrorMap(res.body)}, res.status, nil
		}
		var state map[string]any
		_ = json.Unmarshal(res.body, &state)
		rev, _ := canonicalRevisionSHA256(RedactSecretFields(state))
		eid := entityID
		return builderStateSnapshot{EntityID: &eid, State: state, Revision: rev}, http.StatusOK, nil

	case "configuration", "model":
		if entityID <= 0 {
			return builderStateSnapshot{ErrorBody: map[string]any{"error": "entity_id is required"}}, http.StatusBadRequest, nil
		}
		if h.internalConfigurations == nil {
			return builderStateSnapshot{}, 0, errors.New("internal configuration executor unavailable")
		}
		res, err := h.internalConfigurations.Execute(ctx, projectID, actorID, internalListConfigurations, map[string]any{
			"ids":   strconv.FormatInt(entityID, 10),
			"limit": 1,
		})
		if err != nil {
			return builderStateSnapshot{}, 0, err
		}
		rows := extractRowList(res.body)
		if len(rows) == 0 {
			return builderStateSnapshot{ErrorBody: map[string]any{"error": "configuration not found"}}, http.StatusNotFound, nil
		}
		rev, _ := canonicalRevisionSHA256(RedactSecretFields(rows[0]))
		eid := entityID
		return builderStateSnapshot{EntityID: &eid, State: rows[0], Revision: rev}, http.StatusOK, nil

	case "operation":
		for _, op := range builderAdvancedOperations {
			if op.ID == operationID {
				state := map[string]any{"id": op.ID, "summary": op.Summary, "permission": op.Permission, "destructive": op.Destructive}
				rev, _ := canonicalRevisionSHA256(state)
				return builderStateSnapshot{State: state, Revision: rev}, http.StatusOK, nil
			}
		}
		return builderStateSnapshot{ErrorBody: map[string]any{"error": "unknown operation"}}, http.StatusNotFound, nil
	}
	return builderStateSnapshot{ErrorBody: map[string]any{"error": "unsupported entity_type"}}, http.StatusBadRequest, nil
}

func (h *Handler) executeBuilderPropose(ctx context.Context, projectID objectids.ProjectID, actorID int64, actorPermissions []string, args map[string]any) (internalApplicationExecution, error) {
	if h.builderChangesets == nil {
		return internalApplicationExecution{}, errors.New("builder changeset store unavailable")
	}
	entityType, _ := args["entity_type"].(string)
	op, _ := args["op"].(string)
	if !slices.Contains(builderEntityTypes, entityType) {
		return internalNotificationBadRequest("invalid entity_type")
	}
	if op != "create" && op != "update" && op != "delete" && op != "call" {
		return internalNotificationBadRequest("invalid op")
	}

	changes, _ := args["changes"].(map[string]any)
	entityID, _ := integerArg(args["entity_id"])
	versionID, _ := integerArg(args["version_id"])
	entityName, _ := args["entity_name"].(string)
	baseRevision, _ := args["base_revision"].(string)

	// Guard 1 (#7228): hard-refuse raw secrets / secret-named fields / material routes BEFORE storing anything.
	if entityType == "operation" {
		if IsMaterialEndpointPath(http.MethodPost, "/secrets/"+entityName) ||
			entityName == "post_secrets_secrets" || entityName == "put_secrets_secret" {
			return jsonExecution(http.StatusForbidden, map[string]any{
				"status":  "refused",
				"code":    ErrCodeCredentialsViaForm,
				"message": "Credentials are entered by the user in the credential form, never passed via builder_propose.",
			})
		}
	}
	if field, smuggled := ContainsCredentialMaterial(changes); smuggled {
		return jsonExecution(http.StatusForbidden, map[string]any{
			"status":  "refused",
			"code":    ErrCodeCredentialsViaForm,
			"field":   field,
			"message": "Credentials are entered by the user in the credential form (use {{secret.NAME}} references), never passed as raw arguments.",
		})
	}

	// Guard 1b: reject unsupported (entity_type, op) pairs before staging a changeset.
	if !supportsBuilderMutation(entityType, op) {
		return jsonExecution(http.StatusBadRequest, map[string]any{
			"status":  "invalid",
			"message": fmt.Sprintf("%s is not directly supported for %s; use entity_type='operation'", op, entityType),
		})
	}

	// Guard 2: RBAC check for target (entity_type, op) and changed app-level fields.
	perms := builderEntityPermissions(entityType, op, changes, entityName)
	if len(perms) == 0 {
		return internalNotificationBadRequest("unsupported (entity_type, op) combination")
	}
	if !hasAllPermissions(actorPermissions, perms...) {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions to propose change"})
	}

	var (
		beforeState  map[string]any
		afterState   map[string]any
		rawSHA       string
		destructive  bool
		eidPtr       *int64
		vidPtr       *objectids.ApplicationVersionID
		skillFileOps builderSkillFileOps
	)

	if entityType == "skill" && (op == "create" || op == "update") {
		var fStatus int
		var fCode, fMsg string
		skillFileOps, fStatus, fCode, fMsg = parseBuilderSkillFileOps(op, changes, "files")
		if fStatus != 0 {
			if fCode != "" {
				return jsonExecution(fStatus, map[string]any{
					"status":  "refused",
					"code":    fCode,
					"message": fMsg,
				})
			}
			return jsonExecution(fStatus, map[string]any{"status": "invalid", "message": fMsg})
		}
		if !skillFileOps.empty() && !h.skillFileStorageAvailable() {
			return jsonExecution(http.StatusServiceUnavailable, map[string]any{
				"error": "skill package file storage is unavailable",
			})
		}
	}

	if entityType == "operation" {
		if op != "call" {
			return internalNotificationBadRequest("entity_type=operation requires op=call")
		}
		entry, ok := lookupAdvancedOperation(entityName)
		if !ok {
			return jsonExecution(http.StatusBadRequest, map[string]any{
				"status":  "invalid",
				"message": fmt.Sprintf("unknown operation %q; call builder_find with entity_type='operation'", entityName),
			})
		}
		destructive = entry.Destructive
		afterState = map[string]any{"operation_id": entry.ID, "arguments": changes}
	} else {
		switch op {
		case "create":
			afterState = make(map[string]any, len(changes))
			for k, v := range changes {
				if entityType == "skill" {
					if k == "files" {
						continue
					}
					_, okApp := skillAppLevelFields[k]
					_, okVer := skillVersionLevelFields[k]
					if !okApp && !okVer {
						return jsonExecution(http.StatusBadRequest, map[string]any{
							"status":  "invalid",
							"message": fmt.Sprintf("field %q is not allowed on skill create", k),
						})
					}
				}
				afterState[k] = v
			}
			if errMsg := validateBuilderCreateFields(entityType, afterState); errMsg != "" {
				return jsonExecution(http.StatusBadRequest, map[string]any{"status": "invalid", "message": errMsg})
			}
			if entityType == "skill" && !skillFileOps.empty() {
				if simStatus, simMsg := simulateSkillFileMutations(nil, skillFileOps); simStatus != 0 {
					return jsonExecution(simStatus, map[string]any{"status": "invalid", "message": simMsg})
				}
				serializeBuilderSkillFileOps(afterState, skillFileOps)
			}
		case "update":
			if entityType != "project_context" && entityID <= 0 {
				return internalNotificationBadRequest("entity_id is required for update")
			}
			snap, status, err := h.readBuilderState(ctx, projectID, actorID, entityType, entityID, objectids.ApplicationVersionIDFromInt64(versionID), "")
			if err != nil {
				return internalApplicationExecution{}, err
			}
			if status != http.StatusOK {
				return jsonExecution(status, snap.ErrorBody)
			}
			if baseRevision != "" && !strings.EqualFold(baseRevision, snap.Revision) {
				return jsonExecution(http.StatusConflict, map[string]any{
					"status":           "conflict",
					"message":          "Entity changed since read; re-read before proposing.",
					"current_revision": snap.Revision,
				})
			}
			if _, hasVerName := changes["version_name"]; hasVerName {
				return jsonExecution(http.StatusBadRequest, map[string]any{
					"status":  "invalid",
					"message": "version_name is read-only",
				})
			}
			beforeState = snap.State
			eidPtr = snap.EntityID
			vidPtr = snap.VersionID
			rawSHA = snap.RawSHA
			scalarChanges := changes
			if entityType == "skill" {
				if !skillFileOps.empty() {
					if snap.VersionStatus == "published" {
						return jsonExecution(http.StatusConflict, map[string]any{
							"status":  "conflict",
							"message": "Unpublish first. Cannot modify files of a published version.",
						})
					}
					if snap.VersionStatus == "embedded" {
						return jsonExecution(http.StatusConflict, map[string]any{
							"status":  "conflict",
							"message": "Cannot modify files of an embedded version.",
						})
					}
					if simStatus, simMsg := simulateSkillFileMutations(skillFileEntriesFromState(beforeState), skillFileOps); simStatus != 0 {
						return jsonExecution(simStatus, map[string]any{"status": "invalid", "message": simMsg})
					}
					if len(skillFileOps.DeleteFiles) > 0 {
						destructive = true
					}
				}
				scalarChanges = make(map[string]any, len(changes))
				for k, v := range changes {
					if k == "files" || k == "rename_files" || k == "delete_files" {
						continue
					}
					scalarChanges[k] = v
				}
			}
			var mergeErr string
			afterState, mergeErr = mergeAllowedFields(entityType, beforeState, scalarChanges)
			if mergeErr != "" {
				return jsonExecution(http.StatusBadRequest, map[string]any{"status": "invalid", "message": mergeErr})
			}
			if entityType == "skill" && !skillFileOps.empty() {
				serializeBuilderSkillFileOps(afterState, skillFileOps)
			}
			// `agent` is `openai`: normalize before the diff so it reads unchanged.
			if value, isText := afterState["agent_type"].(string); isText {
				if normalized, accepted := agenttype.Normalize(value); accepted {
					afterState["agent_type"] = normalized
				}
			}
			if len(computeFieldDiff(beforeState, afterState)) == 0 {
				return jsonExecution(http.StatusOK, map[string]any{"status": "unchanged", "message": "Nothing to change."})
			}
		case "delete":
			if entityType != "project_context" && entityID <= 0 {
				return internalNotificationBadRequest("entity_id is required for delete")
			}
			if entityType != "project_context" {
				snap, status, err := h.readBuilderState(ctx, projectID, actorID, entityType, entityID, objectids.ApplicationVersionIDFromInt64(versionID), "")
				if err != nil {
					return internalApplicationExecution{}, err
				}
				if status != http.StatusOK {
					return jsonExecution(status, snap.ErrorBody)
				}
				if baseRevision != "" && !strings.EqualFold(baseRevision, snap.Revision) {
					return jsonExecution(http.StatusConflict, map[string]any{
						"status":           "conflict",
						"message":          "Entity changed since read; re-read before proposing.",
						"current_revision": snap.Revision,
					})
				}
				beforeState = snap.State
				eidPtr = snap.EntityID
				vidPtr = snap.VersionID
			}
			destructive = true
		default:
			return internalNotificationBadRequest("op=call is only valid for entity_type=operation")
		}
	}

	if errMsg := builderAgentTypeRefusal(beforeState, afterState); errMsg != "" {
		return jsonExecution(http.StatusBadRequest, map[string]any{"status": "invalid", "message": errMsg})
	}
	if errMsg := h.validateBuilderLimitsAndComposition(ctx, projectID, entityType, eidPtr, vidPtr, entityName, afterState); errMsg != "" {
		return jsonExecution(http.StatusBadRequest, map[string]any{
			"status":  "invalid",
			"message": errMsg,
		})
	}

	// If base_revision was supplied and matches, retain expected revision inside rawSHA/before comparison.
	var beforeRaw, afterRaw json.RawMessage
	if beforeState != nil {
		beforeRaw, _ = json.Marshal(beforeState)
	}
	if afterState != nil {
		afterRaw, _ = json.Marshal(afterState)
	}
	fingerprint, err := computeBuilderFingerprint(entityType, op, eidPtr, vidPtr, beforeRaw, afterRaw)
	if err != nil {
		return internalApplicationExecution{}, err
	}

	now := time.Now().UTC()
	_, _ = h.builderChangesets.SweepExpired(ctx, projectID, now, builderSweepBatchSize)

	cs, err := h.builderChangesets.FindPendingByFingerprint(ctx, projectID, actorID, fingerprint, now)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	if cs == nil {
		newID, err := newChangesetID()
		if err != nil {
			return internalApplicationExecution{}, err
		}
		created, err := h.builderChangesets.Put(ctx, BuilderChangeset{
			ID:          newID,
			ProjectID:   projectID,
			UserID:      actorID,
			Fingerprint: fingerprint,
			EntityType:  entityType,
			Op:          op,
			EntityID:    eidPtr,
			VersionID:   vidPtr,
			BeforeJSON:  beforeRaw,
			AfterJSON:   afterRaw,
			RawSHA:      rawSHA,
			Destructive: destructive,
			CreatedAt:   now,
			ExpiresAt:   now.Add(BuilderChangesetTTL),
		})
		if err != nil {
			return internalApplicationExecution{}, err
		}
		cs = &created
	}

	statusStr := "ready"
	if cs.Destructive && (cs.ConfirmedBy == nil || *cs.ConfirmedBy != actorID) {
		statusStr = "needs_confirmation"
	}
	diff := summarizeSkillFileDiff(computeFieldDiff(beforeState, afterState), skillFileEntriesFromState(beforeState), skillFileOps)
	resp := map[string]any{
		"status":       statusStr,
		"changeset_id": cs.ID,
		"project_id":   projectID.Int64(),
		"entity_type":  cs.EntityType,
		"op":           cs.Op,
		"destructive":  cs.Destructive,
		"diff":         diff,
		"expires_at":   cs.ExpiresAt.UTC().Format(time.RFC3339),
	}
	if len(skillFileOps.Guidance) > 0 {
		resp["guidance"] = skillFileOps.Guidance
	}
	if baseRevision != "" {
		resp["base_revision"] = baseRevision
	}
	return jsonExecution(http.StatusOK, resp)
}

func (h *Handler) validateBuilderLimitsAndComposition(
	ctx context.Context,
	projectID objectids.ProjectID,
	entityType string,
	entityID *int64, versionID *objectids.ApplicationVersionID,
	entityName string,
	after map[string]any,
) string {
	if after == nil {
		return ""
	}
	if entityType == "agent" || entityType == "pipeline" {
		if name, ok := after["name"].(string); ok && len(name) > entitylimits.MaxNameLength {
			return fmt.Sprintf("name exceeds maximum %d characters", entitylimits.MaxNameLength)
		}
		if desc, ok := after["description"].(string); ok && len(desc) > entitylimits.MaxDescriptionLength {
			return fmt.Sprintf("description exceeds maximum %d characters", entitylimits.MaxDescriptionLength)
		}
		if starters, ok := after["conversation_starters"].([]any); ok && len(starters) > builderMaxStarters {
			return fmt.Sprintf("conversation_starters exceeds maximum %d items", builderMaxStarters)
		}
		instr, _ := after["instructions"].(string)
		agentType, _ := after["agent_type"].(string)
		if entityType == "pipeline" || agentType == "pipeline" {
			if instr != "" {
				if err := pipelinelimits.Check(instr); err != nil {
					return err.Error()
				}
				nodes, _, _, _ := applicationcomposition.ReadPipeline(instr)
				for _, node := range nodes {
					if (entityName != "" && (node.Alias == entityName || node.ID == entityName)) ||
						(after["name"] != nil && (node.Alias == after["name"] || node.ID == after["name"])) ||
						(entityID != nil && node.ID == strconv.FormatInt(*entityID, 10)) {
						return fmt.Sprintf("%s: pipeline node %q introduces a recursive composition cycle", applicationcomposition.Code, node.Alias)
					}
				}
			}
		}
		if h.pool != nil && entityID != nil && versionID != nil && instr != "" {
			if schema, ok := projectSchema(strconv.FormatInt(projectID.Int64(), 10)); ok {
				tx, err := h.pool.Begin(ctx)
				if err == nil {
					defer func() { _ = tx.Rollback(ctx) }()
					checkErr := repos.CheckVersionComposition(ctx, tx, schema, objectids.ApplicationIDFromInt64(*entityID), (*versionID), agentType, instr, true)
					if checkErr != nil {
						return checkErr.Error()
					}
				}
			}
		}
	}
	if entityType == "project_context" {
		if content, ok := after["content"].(string); ok && len(content) > 2500 {
			return "project_context content exceeds 2500 characters"
		}
		if act, ok := after["activation_description"].(string); ok && len(act) > 300 {
			return "activation_description exceeds 300 characters"
		}
	}
	return ""
}

func (h *Handler) executeBuilderApply(r *http.Request, projectID objectids.ProjectID, actorID int64, args map[string]any) (internalApplicationExecution, error) {
	ctx := r.Context()
	if h.builderChangesets == nil {
		return internalApplicationExecution{}, errors.New("builder changeset store unavailable")
	}
	changesetID, _ := args["changeset_id"].(string)
	if len(changesetID) != 32 || !isHex(changesetID) {
		return internalNotificationBadRequest("changeset_id must be a 32-character hex string")
	}

	// Pre-read to verify target permission, optimistic lock, and credential defense-in-depth before claiming.
	preview, err := h.builderChangesets.Get(ctx, projectID, changesetID)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	now := time.Now().UTC()
	if preview == nil || preview.UserID != actorID || !preview.ExpiresAt.After(now) {
		return jsonExecution(http.StatusNotFound, map[string]any{"error": "changeset not found or expired"})
	}
	if preview.Applied {
		return jsonExecution(http.StatusConflict, map[string]any{"error": "changeset already applied"})
	}
	if preview.Destructive && (preview.ConfirmedBy == nil || *preview.ConfirmedBy != actorID) {
		return jsonExecution(http.StatusConflict, map[string]any{
			"status":       "needs_confirmation",
			"changeset_id": preview.ID,
			"message":      "Destructive changeset requires user confirmation before apply.",
		})
	}

	// Defense in depth (#7228): re-check payload for smuggled credentials before claiming apply.
	var afterMap map[string]any
	var skillFileOps builderSkillFileOps
	if len(preview.AfterJSON) > 0 {
		_ = json.Unmarshal(preview.AfterJSON, &afterMap)
		if field, smuggled := ContainsCredentialMaterial(afterMap); smuggled {
			return jsonExecution(http.StatusForbidden, map[string]any{
				"status":  "refused",
				"code":    ErrCodeCredentialsViaForm,
				"field":   field,
				"message": "Credentials are entered by the user in the credential form, never applied by builder.",
			})
		}
		if preview.EntityType == "skill" && (preview.Op == "create" || preview.Op == "update") {
			var fStatus int
			var fCode, fMsg string
			skillFileOps, fStatus, fCode, fMsg = parseBuilderSkillFileOps(preview.Op, afterMap, "file_upserts")
			if fStatus != 0 {
				if fCode != "" {
					return jsonExecution(fStatus, map[string]any{
						"status":  "refused",
						"code":    fCode,
						"message": fMsg,
					})
				}
				return jsonExecution(fStatus, map[string]any{"status": "invalid", "message": fMsg})
			}
			if !skillFileOps.empty() && !h.skillFileStorageAvailable() {
				return jsonExecution(http.StatusServiceUnavailable, map[string]any{
					"error": "skill package file storage is unavailable",
				})
			}
		}
	}

	// Re-check live RBAC immediately inside apply path (including application.update when
	// name/description change) before acquiring the apply lease.
	var beforeMap map[string]any
	if len(preview.BeforeJSON) > 0 {
		_ = json.Unmarshal(preview.BeforeJSON, &beforeMap)
	}
	requiredPerms := []string{builderEntityPermission(preview.EntityType, preview.Op)}
	if preview.EntityType == "operation" {
		opName, _ := afterMap["operation_id"].(string)
		requiredPerms = []string{lookupAdvancedOperationPermission(opName)}
	} else if (preview.EntityType == "agent" || preview.EntityType == "pipeline") && preview.Op == "update" &&
		builderApplicationUpdateNeedsAppWrite(beforeMap, afterMap) {
		requiredPerms = append(requiredPerms, "models.applications.application.update")
	}
	if len(requiredPerms) == 0 || requiredPerms[0] == "" {
		return internalNotificationBadRequest("unsupported changeset operation")
	}
	if allowed, err := h.hasPermissionsForActor(ctx, projectID, actorID, requiredPerms...); err != nil || !allowed {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions inside builder_apply"})
	}

	// Check optimistic revision lock on update/delete (including project_context) before acquiring lease.
	if (preview.Op == "update" || preview.Op == "delete") && len(preview.BeforeJSON) > 0 &&
		(preview.EntityType == "project_context" || preview.EntityID != nil) {
		var targetEntityID int64
		if preview.EntityID != nil {
			targetEntityID = *preview.EntityID
		}
		var verID int64
		if preview.VersionID != nil {
			verID = (*preview.VersionID).Int64()
		}
		expectedRev, _ := canonicalRevisionSHA256(RedactSecretFields(beforeMap))
		snap, status, err := h.readBuilderState(ctx, projectID, actorID, preview.EntityType, targetEntityID, objectids.ApplicationVersionIDFromInt64(verID), "")
		if err != nil {
			return internalApplicationExecution{}, err
		}
		if status != http.StatusOK {
			return jsonExecution(status, snap.ErrorBody)
		}
		if expectedRev != "" && !strings.EqualFold(expectedRev, snap.Revision) {
			return jsonExecution(http.StatusConflict, map[string]any{
				"status":           "conflict",
				"message":          "Entity changed after changeset was proposed; re-read and re-propose.",
				"current_revision": snap.Revision,
			})
		}
		if preview.EntityType == "skill" && preview.Op == "update" && !skillFileOps.empty() {
			if snap.VersionStatus == "published" {
				return jsonExecution(http.StatusConflict, map[string]any{
					"status":  "conflict",
					"message": "Unpublish first. Cannot modify files of a published version.",
				})
			}
			if snap.VersionStatus == "embedded" {
				return jsonExecution(http.StatusConflict, map[string]any{
					"status":  "conflict",
					"message": "Cannot modify files of an embedded version.",
				})
			}
			if simStatus, simMsg := simulateSkillFileMutations(skillFileEntriesFromState(snap.State), skillFileOps); simStatus != 0 {
				return jsonExecution(simStatus, map[string]any{"status": "invalid", "message": simMsg})
			}
		}
	}

	// Phase 1: acquire atomic applying lease (prevents concurrent double-apply while remaining
	// recoverable if downstream fails before any mutation commits).
	claimed, err := h.builderChangesets.ClaimApply(ctx, projectID, actorID, changesetID, now)
	if err != nil {
		switch {
		case errors.Is(err, ErrChangesetNeedsConfirmation):
			return jsonExecution(http.StatusConflict, map[string]any{
				"status":       "needs_confirmation",
				"changeset_id": changesetID,
				"message":      "Destructive changeset requires user confirmation before apply.",
			})
		case errors.Is(err, ErrChangesetAlreadyApplied):
			return jsonExecution(http.StatusConflict, map[string]any{"error": "changeset already applied"})
		case errors.Is(err, ErrChangesetApplying):
			return jsonExecution(http.StatusConflict, map[string]any{"error": "changeset apply is already in progress"})
		case errors.Is(err, ErrChangesetNotFound):
			return jsonExecution(http.StatusNotFound, map[string]any{"error": "changeset not found or expired"})
		default:
			return internalApplicationExecution{}, err
		}
	}

	var claimedBefore map[string]any
	if len(claimed.BeforeJSON) > 0 {
		_ = json.Unmarshal(claimed.BeforeJSON, &claimedBefore)
	}
	res, appliedName, mutated, err := h.dispatchClaimedChangeset(ctx, projectID, actorID, claimed, claimedBefore, afterMap)
	if err != nil || res.status >= http.StatusBadRequest {
		if mutated {
			// A prior sub-step already committed: finalize applied so replay cannot double-mutate.
			_ = h.builderChangesets.CompleteApply(ctx, projectID, actorID, claimed.ID, claimed.ApplyingLeaseID, time.Now().UTC())
			if h.builderAudit != nil {
				auditName := appliedName
				if auditName == "" {
					auditName, _ = afterMap["name"].(string)
				}
				statusCode := int32(res.status)
				reasonCode := "partial_failure"
				var body map[string]any
				if json.Unmarshal(res.body, &body) == nil {
					if code, ok := body["code"].(string); ok && code != "" {
						reasonCode = code
					}
				}
				h.builderAudit.Record(ctx, audit.Event{
					Timestamp:  time.Now().UTC(),
					UserID:     audit.ID(actorID),
					ProjectID:  audit.ID(projectID),
					EventType:  audit.EventTypeAPI,
					Action:     "builder_apply:" + claimed.EntityType + ":" + claimed.Op + ":partial_failure",
					StatusCode: &statusCode,
					IsError:    true,
					ReasonCode: reasonCode,
					EntityType: claimed.EntityType,
					EntityID:   claimed.EntityID,
					EntityName: auditName,
				})
			}
		} else {
			// Pre-mutation error: release lease cleanly so retryable errors do not brick the changeset.
			_ = h.builderChangesets.ReleaseClaim(ctx, projectID, actorID, claimed.ID, claimed.ApplyingLeaseID)
		}
		return res, err
	}

	// Phase 2: finalize durable applied state + applied_at under matching lease.
	if err := h.builderChangesets.CompleteApply(ctx, projectID, actorID, claimed.ID, claimed.ApplyingLeaseID, time.Now().UTC()); err != nil {
		return internalApplicationExecution{}, err
	}

	if h.builderAudit != nil {
		var auditName string
		if appliedName != "" {
			auditName = appliedName
		} else if n, ok := afterMap["name"].(string); ok {
			auditName = n
		}
		h.builderAudit.Record(ctx, audit.Event{
			Timestamp:  time.Now().UTC(),
			UserID:     audit.ID(actorID),
			ProjectID:  audit.ID(projectID),
			EventType:  audit.EventTypeAPI,
			Action:     "builder_apply:" + claimed.EntityType + ":" + claimed.Op,
			EntityType: claimed.EntityType,
			EntityID:   claimed.EntityID,
			EntityName: auditName,
		})
	}
	return withAppliedEntityLink(res, claimed.EntityType, claimed.Op, claimed.EntityID, appliedName), nil
}

func (h *Handler) dispatchClaimedChangeset(
	ctx context.Context,
	projectID objectids.ProjectID, actorID int64,
	cs *BuilderChangeset,
	before, after map[string]any,
) (internalApplicationExecution, string, bool, error) {
	switch cs.EntityType {
	case "agent", "pipeline":
		return h.applyApplicationChangeset(ctx, projectID, actorID, cs, before, after)
	case "skill":
		return h.applySkillChangeset(ctx, projectID, actorID, cs, before, after)
	case "project_context":
		res, name, err := h.applyProjectContextChangeset(ctx, projectID, actorID, cs, after)
		mutated := err == nil && res.status >= http.StatusOK && res.status < http.StatusBadRequest
		return res, name, mutated, err
	case "operation":
		opID, _ := after["operation_id"].(string)
		opArgs, _ := after["arguments"].(map[string]any)
		res, err := h.applyAdvancedOperation(ctx, projectID, actorID, opID, opArgs)
		mutated := err == nil && res.status >= http.StatusOK && res.status < http.StatusBadRequest
		return res, opID, mutated, err
	default:
		res, err := internalNotificationBadRequest("unsupported changeset entity_type")
		return res, "", false, err
	}
}

func (h *Handler) applyApplicationChangeset(
	ctx context.Context,
	projectID objectids.ProjectID, actorID int64,
	cs *BuilderChangeset,
	before, after map[string]any,
) (internalApplicationExecution, string, bool, error) {
	if h.internalApplications == nil {
		return internalApplicationExecution{}, "", false, errors.New("internal application executor unavailable")
	}
	actor := strconv.FormatInt(actorID, 10)
	ctx = auth.ContextWithUser(ctx, auth.User{ID: actor, UserID: actor})
	projStr := strconv.FormatInt(projectID.Int64(), 10)

	switch cs.Op {
	case "create":
		verPayload := map[string]any{"name": "base"}
		for k := range agentVersionLevelFields {
			if v, ok := after[k]; ok {
				verPayload[k] = v
			}
		}
		if cs.EntityType == "pipeline" {
			verPayload["agent_type"] = "pipeline"
		}
		createArgs := map[string]any{
			"name":        after["name"],
			"description": after["description"],
			"versions":    []any{verPayload},
		}
		if cs.EntityType == "pipeline" {
			createArgs["type"] = "pipeline"
		}
		res, err := h.internalApplications.Execute(ctx, projectID, actorID, internalCreateApplication, createArgs)
		name, _ := after["name"].(string)
		mutated := err == nil && res.status >= http.StatusOK && res.status < http.StatusBadRequest
		return res, name, mutated, err

	case "update":
		if cs.EntityID == nil {
			res, err := internalNotificationBadRequest("missing entity_id")
			return res, "", false, err
		}
		appID := *cs.EntityID
		var lastRes internalApplicationExecution
		mutated := false

		// Execute version instruction patch & version fields BEFORE app-level rename/description
		// so optimistic expected_instructions_sha256 conflicts fail cleanly without partial writes.
		if cs.VersionID != nil {
			verID := *cs.VersionID
			instrAfter, hasInstrAfter := after["instructions"].(string)
			instrBefore, _ := before["instructions"].(string)
			if hasInstrAfter && instrAfter != instrBefore {
				expectedSHA := cs.RawSHA
				if expectedSHA == "" {
					expectedSHA = instructionsSHA256(instrBefore)
				}
				patchRes, err := h.internalApplications.Execute(ctx, projectID, actorID, internalPatchInstructions, map[string]any{
					"application_id":               appID,
					"version_id":                   verID.Int64(),
					"expected_instructions_sha256": expectedSHA,
					"replacement":                  instrAfter,
					"replace_all":                  true,
				})
				if err != nil || patchRes.status >= http.StatusBadRequest {
					return patchRes, "", mutated, err
				}
				mutated = true
				lastRes = patchRes
			}

			verUpdate := map[string]any{"application_id": appID, "version_id": verID.Int64()}
			verFieldsChanged := false
			for k := range agentVersionLevelFields {
				if k == "instructions" {
					continue
				}
				bJSON, _ := json.Marshal(before[k])
				aJSON, _ := json.Marshal(after[k])
				if _, present := after[k]; present && string(bJSON) != string(aJSON) {
					verUpdate[k] = after[k]
					verFieldsChanged = true
				}
			}
			if verFieldsChanged {
				verRes, err := h.internalApplications.Execute(ctx, projectID, actorID, internalUpdateVersion, verUpdate)
				if err != nil || verRes.status >= http.StatusBadRequest {
					return verRes, "", mutated, err
				}
				mutated = true
				lastRes = verRes
			}
		}

		appChanged := false
		appUpdate := map[string]any{}
		for k := range agentAppLevelFields {
			if aVal, ok := after[k]; ok && fmt.Sprint(aVal) != fmt.Sprint(before[k]) {
				appUpdate[k] = aVal
				appChanged = true
			}
		}
		if appChanged {
			pgExec, ok := h.internalApplications.(*postgresInternalApplicationExecutor)
			if !ok || pgExec.applications == nil {
				res, err := internalNotificationBadRequest("application update handler unavailable")
				return res, "", mutated, err
			}
			appRes, err := invokeInternalHandler(ctx, http.MethodPut, nil, appUpdate, map[string]string{
				"projectID":     projStr,
				"applicationID": strconv.FormatInt(appID, 10),
			}, pgExec.applications.Update)
			if err != nil || appRes.status >= http.StatusBadRequest {
				return appRes, "", mutated, err
			}
			mutated = true
			lastRes = appRes
		}

		if lastRes.status == 0 {
			res, err := jsonExecution(http.StatusOK, map[string]any{"status": "applied", "changeset_id": cs.ID})
			return res, "", mutated, err
		}
		name, _ := after["name"].(string)
		return lastRes, name, mutated, nil

	case "delete":
		if cs.EntityID == nil {
			res, err := internalNotificationBadRequest("missing entity_id")
			return res, "", false, err
		}
		pgExec, ok := h.internalApplications.(*postgresInternalApplicationExecutor)
		if !ok || pgExec.applications == nil {
			return internalApplicationExecution{}, "", false, errors.New("application delete handler unavailable")
		}
		res, err := invokeInternalHandler(ctx, http.MethodDelete, nil, nil, map[string]string{
			"projectID":     projStr,
			"applicationID": strconv.FormatInt(*cs.EntityID, 10),
		}, pgExec.applications.Delete)
		mutated := err == nil && res.status >= http.StatusOK && res.status < http.StatusBadRequest
		return res, "", mutated, err
	}
	res, err := internalNotificationBadRequest("unsupported application op")
	return res, "", false, err
}

// skillFilesContinueHint tells the caller how to finish after a partial apply.
// The changeset is closed, so the remaining work is a new proposal.
const skillFilesContinueHint = "The changeset is closed. Read the skill again with builder_read, then propose an update for this skill that carries the files listed under remaining."

func skillUpsertPaths(files []builderSkillFileUpsert) []string {
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	return paths
}

func (h *Handler) applySkillChangeset(ctx context.Context, projectID objectids.ProjectID, actorID int64, cs *BuilderChangeset, before, after map[string]any) (internalApplicationExecution, string, bool, error) {
	if h.internalSkills == nil {
		return internalApplicationExecution{}, "", false, errors.New("internal skill executor unavailable")
	}
	fileOps, fStatus, fCode, fMsg := parseBuilderSkillFileOps(cs.Op, after, "file_upserts")
	if fStatus != 0 {
		if fCode != "" {
			res, err := jsonExecution(fStatus, map[string]any{"status": "refused", "code": fCode, "message": fMsg})
			return res, "", false, err
		}
		res, err := jsonExecution(fStatus, map[string]any{"status": "invalid", "message": fMsg})
		return res, "", false, err
	}
	switch cs.Op {
	case "create":
		ver := map[string]any{"name": "base"}
		for k := range skillVersionLevelFields {
			if v, ok := after[k]; ok {
				ver[k] = v
			}
		}
		res, err := h.internalSkills.Execute(ctx, projectID, actorID, internalCreateSkill, map[string]any{
			"name":        after["name"],
			"description": after["description"],
			"versions":    []any{ver},
		})
		name, _ := after["name"].(string)
		if err != nil || res.status < http.StatusOK || res.status >= http.StatusBadRequest {
			return res, name, false, err
		}
		if fileOps.empty() {
			return res, name, true, nil
		}
		var createdBody map[string]any
		_ = json.Unmarshal(res.body, &createdBody)
		skillID := scalarArgument(createdBody["id"])
		versionID := scalarArgument(createdBody["version_id"])
		if versionID == "" {
			versionID = scalarArgument(createdBody["default_version_id"])
		}
		if skillID == "" || versionID == "" {
			partialRes, encErr := jsonExecution(http.StatusUnprocessableEntity, map[string]any{
				"status":          "partial_failure",
				"code":            "skill_files_partial_failure",
				"created":         true,
				"skill_id":        skillID,
				"version_id":      versionID,
				"succeeded_files": []string{},
				"failed_file":     fileOps.Files[0].Path,
				"remaining":       map[string]any{"files": skillUpsertPaths(fileOps.Files)},
				"next_step":       skillFilesContinueHint,
				"error":           "created skill response did not contain skill_id/version_id for file writes",
			})
			return partialRes, name, true, encErr
		}
		succeeded := make([]string, 0, len(fileOps.Files))
		var lastManifest string
		for _, f := range fileOps.Files {
			putRes, putErr := h.internalSkills.Execute(ctx, projectID, actorID, internalPutSkillFile, map[string]any{
				"skill_id":   skillID,
				"version_id": versionID,
				"path":       f.Path,
				"content":    f.Content,
			})
			if putErr != nil || putRes.status < http.StatusOK || putRes.status >= http.StatusBadRequest {
				partialRes, encErr := jsonExecution(partialFailureStatus(putRes.status), map[string]any{
					"status":          "partial_failure",
					"code":            "skill_files_partial_failure",
					"created":         true,
					"skill_id":        skillID,
					"version_id":      versionID,
					"succeeded_files": succeeded,
					"failed_file":     f.Path,
					"remaining":       map[string]any{"files": skillUpsertPaths(fileOps.Files[len(succeeded):])},
					"next_step":       skillFilesContinueHint,
					"error":           extractSkillFileErrorMessage(putRes, putErr),
				})
				return partialRes, name, true, encErr
			}
			succeeded = append(succeeded, f.Path)
			var putBody map[string]any
			if json.Unmarshal(putRes.body, &putBody) == nil {
				if m, ok := putBody["manifest_sha256"].(string); ok && m != "" {
					lastManifest = m
				}
			}
		}
		if createdBody != nil {
			createdBody["written_files"] = succeeded
			if lastManifest != "" {
				createdBody["manifest_sha256"] = lastManifest
			}
			if len(fileOps.Guidance) > 0 {
				createdBody["guidance"] = fileOps.Guidance
			}
			if encoded, encErr := json.Marshal(createdBody); encErr == nil {
				res.body = encoded
			}
		}
		return res, name, true, nil

	case "update":
		if cs.EntityID == nil {
			res, err := internalNotificationBadRequest("missing entity_id")
			return res, "", false, err
		}
		skillID := strconv.FormatInt(*cs.EntityID, 10)
		var versionID string
		if cs.VersionID != nil {
			versionID = cs.VersionID.String()
		}
		name, _ := after["name"].(string)

		scalarChanged := false
		for k := range skillAppLevelFields {
			bJSON, _ := json.Marshal(before[k])
			aJSON, _ := json.Marshal(after[k])
			if _, ok := after[k]; ok && string(bJSON) != string(aJSON) {
				scalarChanged = true
				break
			}
		}
		if !scalarChanged {
			for k := range skillVersionLevelFields {
				bJSON, _ := json.Marshal(before[k])
				aJSON, _ := json.Marshal(after[k])
				if _, ok := after[k]; ok && string(bJSON) != string(aJSON) {
					scalarChanged = true
					break
				}
			}
		}

		var lastRes internalApplicationExecution
		var lastManifest string
		mutated := false
		deletedFiles := make([]string, 0, len(fileOps.DeleteFiles))
		renamedFiles := make([]map[string]string, 0, len(fileOps.RenameFiles))
		writtenFiles := make([]string, 0, len(fileOps.Files))

		if scalarChanged || fileOps.empty() {
			args := map[string]any{"skill_id": *cs.EntityID}
			for k := range skillAppLevelFields {
				if v, ok := after[k]; ok {
					args[k] = v
				}
			}
			ver := map[string]any{}
			if cs.VersionID != nil {
				ver["id"] = cs.VersionID.Int64()
			}
			for k := range skillVersionLevelFields {
				if v, ok := after[k]; ok {
					ver[k] = v
				}
			}
			if len(ver) > 0 {
				args["version"] = ver
			}
			res, err := h.internalSkills.Execute(ctx, projectID, actorID, internalUpdateSkill, args)
			if err != nil || res.status < http.StatusOK || res.status >= http.StatusBadRequest {
				return res, name, mutated, err
			}
			mutated = true
			lastRes = res
		}

		// Every file step must find the files as the proposal saw them, and
		// afterwards as the step before it left them: the manifest that each
		// step returns is the one the next step expects.
		expectedManifest, guarded := "", false
		if _, hasFiles := before["files"]; hasFiles {
			guarded = true
			expectedManifest, _ = before["manifest_sha256"].(string)
		}
		guard := func(args map[string]any) {
			if guarded {
				args[expectedManifestArgument] = expectedManifest
			}
		}
		track := func(body []byte) {
			var parsed map[string]any
			if json.Unmarshal(body, &parsed) != nil {
				return
			}
			if m, ok := parsed["manifest_sha256"].(string); ok {
				lastManifest = m
				expectedManifest = m
			}
		}

		partialFailure := func(opKind, failedPath string, opRes internalApplicationExecution, opErr error, doneDeletes, doneRenames, donePuts int) (internalApplicationExecution, string, bool, error) {
			remainingRenames := make([]map[string]string, 0, len(fileOps.RenameFiles))
			for _, ren := range fileOps.RenameFiles[doneRenames:] {
				remainingRenames = append(remainingRenames, map[string]string{"from": ren.From, "to": ren.To})
			}
			remainingWrites := make([]string, 0, len(fileOps.Files))
			for _, f := range fileOps.Files[donePuts:] {
				remainingWrites = append(remainingWrites, f.Path)
			}
			partialRes, encErr := jsonExecution(partialFailureStatus(opRes.status), map[string]any{
				"status":          "partial_failure",
				"code":            "skill_files_partial_failure",
				"skill_id":        skillID,
				"version_id":      versionID,
				"failed_op":       opKind,
				"failed_file":     failedPath,
				"deleted_files":   deletedFiles,
				"renamed_files":   renamedFiles,
				"succeeded_files": writtenFiles,
				"remaining": map[string]any{
					"delete_files": append([]string{}, fileOps.DeleteFiles[doneDeletes:]...),
					"rename_files": remainingRenames,
					"files":        remainingWrites,
				},
				"next_step": skillFilesContinueHint,
				"error":     extractSkillFileErrorMessage(opRes, opErr),
			})
			return partialRes, name, true, encErr
		}

		for di, delPath := range fileOps.DeleteFiles {
			delArgs := map[string]any{"skill_id": *cs.EntityID, "path": delPath}
			if cs.VersionID != nil {
				delArgs["version_id"] = cs.VersionID.Int64()
			}
			guard(delArgs)
			delRes, delErr := h.internalSkills.Execute(withBuilderApplyCall(ctx), projectID, actorID, internalDeleteSkillFile, delArgs)
			if delErr != nil || delRes.status < http.StatusOK || delRes.status >= http.StatusBadRequest {
				if !mutated {
					return delRes, name, false, delErr
				}
				return partialFailure("delete", delPath, delRes, delErr, di, 0, 0)
			}
			mutated = true
			deletedFiles = append(deletedFiles, delPath)
			track(delRes.body)
			lastRes = delRes
		}

		for ri, ren := range fileOps.RenameFiles {
			renArgs := map[string]any{"skill_id": *cs.EntityID, "path": ren.From, "new_path": ren.To}
			if cs.VersionID != nil {
				renArgs["version_id"] = cs.VersionID.Int64()
			}
			guard(renArgs)
			renRes, renErr := h.internalSkills.Execute(withBuilderApplyCall(ctx), projectID, actorID, internalRenameSkillFile, renArgs)
			if renErr != nil || renRes.status < http.StatusOK || renRes.status >= http.StatusBadRequest {
				if !mutated {
					return renRes, name, false, renErr
				}
				return partialFailure("rename", ren.From+" -> "+ren.To, renRes, renErr, len(fileOps.DeleteFiles), ri, 0)
			}
			mutated = true
			renamedFiles = append(renamedFiles, map[string]string{"from": ren.From, "to": ren.To})
			track(renRes.body)
			lastRes = renRes
		}

		for pi, f := range fileOps.Files {
			putArgs := map[string]any{"skill_id": *cs.EntityID, "path": f.Path, "content": f.Content}
			if cs.VersionID != nil {
				putArgs["version_id"] = cs.VersionID.Int64()
			}
			guard(putArgs)
			putRes, putErr := h.internalSkills.Execute(withBuilderApplyCall(ctx), projectID, actorID, internalPutSkillFile, putArgs)
			if putErr != nil || putRes.status < http.StatusOK || putRes.status >= http.StatusBadRequest {
				if !mutated {
					return putRes, name, false, putErr
				}
				return partialFailure("put", f.Path, putRes, putErr, len(fileOps.DeleteFiles), len(fileOps.RenameFiles), pi)
			}
			mutated = true
			writtenFiles = append(writtenFiles, f.Path)
			track(putRes.body)
			lastRes = putRes
		}

		if !fileOps.empty() {
			summary := map[string]any{
				"id":       skillID,
				"skill_id": skillID,
				"status":   "updated",
			}
			if versionID != "" {
				summary["version_id"] = versionID
			}
			if lastManifest != "" {
				summary["manifest_sha256"] = lastManifest
			}
			if len(deletedFiles) > 0 {
				summary["deleted_files"] = deletedFiles
			}
			if len(renamedFiles) > 0 {
				summary["renamed_files"] = renamedFiles
			}
			if len(writtenFiles) > 0 {
				summary["written_files"] = writtenFiles
			}
			if len(fileOps.Guidance) > 0 {
				summary["guidance"] = fileOps.Guidance
			}
			out, encErr := jsonExecution(http.StatusOK, summary)
			return out, name, mutated, encErr
		}
		return lastRes, name, mutated, nil

	case "delete":
		if cs.EntityID == nil {
			res, err := internalNotificationBadRequest("missing entity_id")
			return res, "", false, err
		}
		repoExec, ok := h.internalSkills.(*repositoryInternalSkillExecutor)
		if !ok || repoExec.repo == nil {
			return internalApplicationExecution{}, "", false, errors.New("skill delete repo unavailable")
		}
		if err := repoExec.repo.Delete(ctx, strconv.FormatInt(projectID.Int64(), 10), strconv.FormatInt(*cs.EntityID, 10)); err != nil {
			return internalApplicationExecution{}, "", false, err
		}
		res, err := jsonExecution(http.StatusOK, map[string]any{"status": "deleted", "skill_id": *cs.EntityID})
		return res, "", true, err
	}
	res, err := internalNotificationBadRequest("unsupported skill op")
	return res, "", false, err
}

func (h *Handler) applyProjectContextChangeset(ctx context.Context, projectID objectids.ProjectID, actorID int64, cs *BuilderChangeset, after map[string]any) (internalApplicationExecution, string, error) {
	if h.internalProjectContext == nil {
		return internalApplicationExecution{}, "", errors.New("internal project context executor unavailable")
	}
	if cs.Op == "delete" {
		res, err := h.internalProjectContext.Execute(ctx, projectID, actorID, internalDeleteProjectContext, map[string]any{})
		return res, "project_context", err
	}
	res, err := h.internalProjectContext.Execute(ctx, projectID, actorID, internalUpdateProjectContext, after)
	return res, "project_context", err
}

func (h *Handler) applyAdvancedOperation(ctx context.Context, projectID objectids.ProjectID, actorID int64, opID string, opArgs map[string]any) (internalApplicationExecution, error) {
	switch opID {
	case "post_elitea_core_tools":
		if h.internalToolkits == nil {
			return internalApplicationExecution{}, errors.New("internal toolkit executor unavailable")
		}
		return h.internalToolkits.Execute(ctx, projectID, actorID, internalCreateToolkit, opArgs)
	case "put_elitea_core_tool":
		if h.internalToolkits == nil {
			return internalApplicationExecution{}, errors.New("internal toolkit executor unavailable")
		}
		return h.internalToolkits.Execute(ctx, projectID, actorID, internalUpdateToolkit, opArgs)
	case "patch_elitea_core_application_relation":
		if h.internalApplications == nil {
			return internalApplicationExecution{}, errors.New("internal application executor unavailable")
		}
		return h.internalApplications.Execute(ctx, projectID, actorID, internalUpdateAgentRelation, opArgs)
	case "patch_elitea_core_skill":
		if h.internalSkills == nil {
			return internalApplicationExecution{}, errors.New("internal skill executor unavailable")
		}
		return h.internalSkills.Execute(ctx, projectID, actorID, internalUpdateSkillRelation, opArgs)
	case "post_configurations_configurations":
		if h.internalConfigurations == nil {
			return internalApplicationExecution{}, errors.New("internal configuration executor unavailable")
		}
		return h.internalConfigurations.Execute(ctx, projectID, actorID, internalCreateConfiguration, opArgs)
	case "put_configurations_configuration":
		if h.internalConfigurations == nil {
			return internalApplicationExecution{}, errors.New("internal configuration executor unavailable")
		}
		return h.internalConfigurations.Execute(ctx, projectID, actorID, internalUpdateConfiguration, opArgs)
	case "delete_prompt_lib_project-context":
		if h.internalProjectContext == nil {
			return internalApplicationExecution{}, errors.New("internal project context executor unavailable")
		}
		return h.internalProjectContext.Execute(ctx, projectID, actorID, internalDeleteProjectContext, map[string]any{})
	default:
		return internalNotificationBadRequest("unsupported builder operation")
	}
}

func (h *Handler) executeBuilderRef(args map[string]any) (internalApplicationExecution, error) {
	topic, _ := args["topic"].(string)
	doc, topics, ok := lookupBuilderRef(topic)
	if !ok {
		return jsonExecution(http.StatusNotFound, map[string]any{
			"error":            fmt.Sprintf("unknown topic %q", topic),
			"available_topics": topics,
		})
	}
	return jsonExecution(http.StatusOK, doc)
}

func validateBuilderCreateFields(entityType string, fields map[string]any) string {
	switch entityType {
	case "agent":
		if s, _ := fields["name"].(string); strings.TrimSpace(s) == "" {
			return "agent requires non-empty name"
		}
		if s, _ := fields["description"].(string); strings.TrimSpace(s) == "" {
			return "agent requires non-empty description"
		}
	case "pipeline":
		if s, _ := fields["name"].(string); strings.TrimSpace(s) == "" {
			return "pipeline requires non-empty name"
		}
		if s, _ := fields["instructions"].(string); strings.TrimSpace(s) == "" {
			return "pipeline requires non-empty instructions"
		}
	case "skill":
		for _, req := range []string{"name", "description", "instructions"} {
			if s, _ := fields[req].(string); strings.TrimSpace(s) == "" {
				return fmt.Sprintf("skill requires non-empty %s", req)
			}
		}
	case "project_context":
		if _, ok := fields["content"].(string); !ok {
			return "project_context requires content"
		}
	default:
		return fmt.Sprintf("create is not directly supported for %s; use entity_type='operation'", entityType)
	}
	return ""
}

func mergeAllowedFields(entityType string, before, changes map[string]any) (map[string]any, string) {
	after := make(map[string]any, len(before))
	maps.Copy(after, before)
	for k, v := range changes {
		var allowed bool
		switch entityType {
		case "agent", "pipeline":
			_, okApp := agentAppLevelFields[k]
			_, okVer := agentVersionLevelFields[k]
			allowed = okApp || okVer
		case "skill":
			_, okApp := skillAppLevelFields[k]
			_, okVer := skillVersionLevelFields[k]
			allowed = okApp || okVer
		case "project_context":
			_, allowed = projectContextAllowedFields[k]
		}
		if !allowed {
			return nil, fmt.Sprintf("field %q is not editable on %s", k, entityType)
		}
		after[k] = v
	}
	return after, ""
}

func lookupAdvancedOperation(opID string) (builderOperationEntry, bool) {
	for _, op := range builderAdvancedOperations {
		if op.ID == opID {
			return op, true
		}
	}
	return builderOperationEntry{}, false
}

func lookupAdvancedOperationPermission(opID string) string {
	if op, ok := lookupAdvancedOperation(opID); ok {
		return op.Permission
	}
	return ""
}

func extractRowList(raw []byte) []map[string]any {
	var asSlice []map[string]any
	if json.Unmarshal(raw, &asSlice) == nil && asSlice != nil {
		return asSlice
	}
	var asObj map[string]any
	if json.Unmarshal(raw, &asObj) == nil && asObj != nil {
		for _, key := range []string{"rows", "items", "data"} {
			if arr, ok := asObj[key].([]any); ok {
				out := make([]map[string]any, 0, len(arr))
				for _, el := range arr {
					if m, ok := el.(map[string]any); ok {
						out = append(out, m)
					}
				}
				return out
			}
		}
	}
	return []map[string]any{}
}

func compactDiscoveryItems(resp any, entityType, section string, limit int) []map[string]any {
	encoded, err := json.Marshal(resp)
	if err != nil {
		return []map[string]any{}
	}
	var obj map[string]any
	if json.Unmarshal(encoded, &obj) != nil {
		return []map[string]any{}
	}
	rawList, _ := obj[section].([]any)
	out := make([]map[string]any, 0, len(rawList))
	for _, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, map[string]any{
			"id":          m["id"],
			"entity_type": entityType,
			"name":        m["name"],
			"type":        m["type"],
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func decodeErrorMap(raw []byte) map[string]any {
	var body map[string]any
	if json.Unmarshal(raw, &body) == nil && body != nil {
		return body
	}
	return map[string]any{"error": string(raw)}
}

// ConfirmChangeset records explicit user confirmation for a destructive builder
// changeset. It is exposed strictly on authenticated user routes (never eio1. or
// CredentialKindRun) and re-checks target RBAC and ownership before confirming.
func (h *Handler) ConfirmChangeset(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.builderChangesets == nil || h.permissions == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "builder changeset service unavailable"})
		return
	}
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication required"})
		return
	}
	if _, isOBO := InternalOBOClaimsFromContext(r.Context()); isOBO || user.CredentialKind == auth.CredentialKindRun {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "internal run tokens cannot confirm destructive changesets",
		})
		return
	}
	projectID, ok := runProjectID(r)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid projectID"})
		return
	}
	changesetID := strings.TrimSpace(chi.URLParam(r, "changesetID"))
	if len(changesetID) != 32 || !isHex(changesetID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "changesetID must be a 32-character hex string"})
		return
	}
	resolution, err := h.permissions.ResolvePermissions(
		r.Context(), user, runPermissionMode, strconv.FormatInt(projectID.Int64(), 10),
	)
	if err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "permission resolution failed"})
		return
	}
	if resolution.UserID <= 0 {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unresolvable user"})
		return
	}

	now := time.Now().UTC()
	cs, err := h.builderChangesets.Get(r.Context(), projectID, changesetID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to load changeset"})
		return
	}
	if cs == nil || cs.UserID != resolution.UserID || !cs.ExpiresAt.After(now) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "changeset not found or expired"})
		return
	}
	if cs.Applied {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "changeset already applied"})
		return
	}
	var afterMap, beforeMap map[string]any
	if len(cs.AfterJSON) > 0 {
		_ = json.Unmarshal(cs.AfterJSON, &afterMap)
	}
	if len(cs.BeforeJSON) > 0 {
		_ = json.Unmarshal(cs.BeforeJSON, &beforeMap)
	}
	opName, _ := afterMap["operation_id"].(string)
	required := builderEntityPermissions(cs.EntityType, cs.Op, afterMap, opName)
	if (cs.EntityType == "agent" || cs.EntityType == "pipeline") && cs.Op == "update" &&
		builderApplicationUpdateNeedsAppWrite(beforeMap, afterMap) {
		required = append(required, "models.applications.application.update")
	}
	if len(required) == 0 || !hasAllPermissions(resolution.Permissions, required...) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "insufficient permissions to confirm changeset"})
		return
	}
	confirmed, err := h.builderChangesets.Confirm(r.Context(), projectID, resolution.UserID, changesetID, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to confirm changeset"})
		return
	}
	if !confirmed {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "changeset could not be confirmed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "confirmed",
		"changeset_id": changesetID,
		"confirmed_by": resolution.UserID,
	})
}

var _ = pgxpool.Pool{}

// builderAgentTypeRefusal refuses a changeset that sets an agent_type the
// runtime cannot run (#3742). A value the stored agent already has is left
// alone, so an agent stored with an older type can still be edited; only a
// change to a value that is not runnable is refused.
func builderAgentTypeRefusal(before, after map[string]any) string {
	raw, present := after["agent_type"]
	if !present || raw == nil || raw == "" {
		return ""
	}
	value, _ := raw.(string)
	if normalized, accepted := agenttype.Normalize(value); accepted {
		after["agent_type"] = normalized
		return ""
	}
	if stored, ok := before["agent_type"].(string); ok && stored == value {
		return ""
	}
	return agenttype.Message(fmt.Sprint(raw))
}
