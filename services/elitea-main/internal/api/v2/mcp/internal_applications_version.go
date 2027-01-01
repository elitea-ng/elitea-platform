package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinedraft"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agenttype"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/citations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/internaltools"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/keepready"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/outputcontract"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/proactivity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/projectskills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolenvelope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/toolrelation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type internalVersionState struct {
	id                   objectids.ApplicationVersionID
	applicationID        objectids.ApplicationID
	name                 string
	status               string
	authorID             objectids.UserID
	createdAt            time.Time
	agentType            string
	instructions         string
	welcomeMessage       string
	llmSettings          map[string]any
	conversationStarters []any
	meta                 map[string]any
	pipelineSettings     map[string]any
}

type internalVersionBackup struct {
	id   objectids.ApplicationVersionID
	name string
}

func (executor *postgresInternalApplicationExecutor) updateVersion(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorID objectids.UserID,
	arguments map[string]any,
) (internalApplicationExecution, error) {
	applicationID, versionID, err := typedApplicationVersionIDs(arguments)
	if err != nil {
		return internalApplicationBadRequest(err.Error())
	}
	schema, ok := projectSchema(projectID.String())
	if !ok {
		return internalApplicationExecution{}, errors.New("internal application project is invalid")
	}

	tx, err := executor.pool.Begin(ctx)
	if err != nil {
		return internalApplicationExecution{}, fmt.Errorf("begin internal application update: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	state, err := lockInternalVersion(ctx, tx, schema, applicationID, versionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return internalApplicationNotFound()
	}
	if err != nil {
		return internalApplicationExecution{}, fmt.Errorf("lock internal application version: %w", err)
	}
	if state.status == "published" || state.status == "embedded" {
		return internalApplicationConflict(fmt.Sprintf(
			"Version id %s is %s and can not be updated", versionID, state.status,
		))
	}
	if kind, _ := state.meta["origin_kind"].(string); kind == "installed" {
		// ADR-0051: the definition of an installed agent is read-only.
		return internalApplicationConflict("This agent was installed from the Marketplace. Its definition is read-only. Fork it to change it.")
	}

	update, problem := parseInternalVersionUpdate(arguments, state)
	if problem != nil {
		return *problem, nil
	}
	if refused, err := refuseUnknownToolkits(ctx, tx, schema, update.toolLinks); refused != nil || err != nil {
		if refused != nil {
			return *refused, err
		}
		return internalApplicationExecution{}, err
	}
	// FU-244: a kind switch walks the stored composition as the new kind; a
	// switch to a pipeline first bounds the stored text it will run, as the
	// REST write does (checkStoredPipelineInstructions).
	if agentType, _ := arguments["agent_type"].(string); agentType != "" && agentType != state.agentType {
		if agentType == "pipeline" {
			if err := pipelinelimits.Check(state.instructions); err != nil {
				return internalApplicationBadRequest(err.Error())
			}
			if err := repos.CheckHTTPActionOperations(ctx, tx, projectID, state.instructions); err != nil {
				if refusal := pipelinelimits.Refusal(err); refusal != nil {
					return internalApplicationBadRequest(refusal.Message)
				}
				return internalApplicationExecution{}, fmt.Errorf("check http action operations: %w", err)
			}
			if err := repos.CheckDBActionOperations(ctx, tx, projectID, state.instructions); err != nil {
				if refusal := pipelinelimits.Refusal(err); refusal != nil {
					return internalApplicationBadRequest(refusal.Message)
				}
				return internalApplicationExecution{}, fmt.Errorf("check db action operations: %w", err)
			}
		}
		if refused, err := refuseInternalComposition(ctx, tx, schema, applicationID, versionID, agentType, state.instructions, false); refused != nil || err != nil {
			return *refused, err
		}
	}
	backup, err := cloneInternalVersion(ctx, tx, schema, projectID, state, actorID, time.Now().UTC())
	if err != nil {
		if isUniqueViolation(err) {
			return internalApplicationBadRequest("a backup version with this name already exists")
		}
		return internalApplicationExecution{}, fmt.Errorf("clone internal application version: %w", err)
	}
	if err := applyInternalVersionUpdate(ctx, tx, schema, state, actorID, update); err != nil {
		if isUniqueViolation(err) {
			return internalApplicationBadRequest("version name already exists")
		}
		return internalApplicationExecution{}, fmt.Errorf("update internal application version: %w", err)
	}
	updated, err := readInternalVersion(ctx, tx, schema, applicationID, versionID, false)
	if err != nil {
		return internalApplicationExecution{}, fmt.Errorf("read updated internal application version: %w", err)
	}
	response, err := internalVersionResponse(ctx, tx, schema, updated, backup)
	if err != nil {
		return internalApplicationExecution{}, fmt.Errorf("build internal application update response: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return internalApplicationExecution{}, fmt.Errorf("commit internal application update: %w", err)
	}
	return jsonExecution(http.StatusCreated, response)
}

func (executor *postgresInternalApplicationExecutor) patchInstructions(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorID objectids.UserID,
	arguments map[string]any,
) (internalApplicationExecution, error) {
	applicationID, versionID, err := typedApplicationVersionIDs(arguments)
	if err != nil {
		return internalApplicationBadRequest(err.Error())
	}
	expected, _ := arguments["expected_instructions_sha256"].(string)
	if len(expected) != sha256.Size*2 || !isHex(expected) {
		return internalApplicationBadRequest("expected_instructions_sha256 must be a 64-character hexadecimal string")
	}
	replacement, ok := arguments["replacement"].(string)
	if !ok {
		return internalApplicationBadRequest("replacement must be a string")
	}
	replaceAll, _ := arguments["replace_all"].(bool)
	oldText, _ := arguments["old_text"].(string)
	if !replaceAll && oldText == "" {
		return internalApplicationBadRequest("old_text is required unless replace_all is true")
	}
	schema, ok := projectSchema(projectID.String())
	if !ok {
		return internalApplicationExecution{}, errors.New("internal application project is invalid")
	}

	tx, err := executor.pool.Begin(ctx)
	if err != nil {
		return internalApplicationExecution{}, fmt.Errorf("begin internal instruction patch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	state, err := lockInternalVersion(ctx, tx, schema, applicationID, versionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return internalApplicationNotFound()
	}
	if err != nil {
		return internalApplicationExecution{}, fmt.Errorf("lock internal application version: %w", err)
	}
	if state.status == "published" || state.status == "embedded" {
		return internalApplicationConflict(fmt.Sprintf(
			"Version id %s is %s and can not be updated", versionID, state.status,
		))
	}
	if kind, _ := state.meta["origin_kind"].(string); kind == "installed" {
		// ADR-0051: the definition of an installed agent is read-only.
		return internalApplicationConflict("This agent was installed from the Marketplace. Its definition is read-only. Fork it to change it.")
	}
	if !strings.EqualFold(expected, instructionsSHA256(state.instructions)) {
		return internalApplicationConflict("Instructions changed after they were read. Read the version again and retry.")
	}

	updatedInstructions := replacement
	if !replaceAll {
		occurrences := strings.Count(state.instructions, oldText)
		if occurrences != 1 {
			return internalApplicationConflict(fmt.Sprintf(
				"old_text must match exactly once; found %d matches.", occurrences,
			))
		}
		updatedInstructions = strings.Replace(state.instructions, oldText, replacement, 1)
	}
	if strings.TrimSpace(updatedInstructions) == "" {
		return internalApplicationConflict("Refusing to replace non-empty instructions with empty content.")
	}
	if updatedInstructions == state.instructions {
		return internalApplicationConflict("The patch would not change the instructions.")
	}

	// The patch writes new pipeline text, so it carries the same save-time
	// bound as the REST writes (pipelinelimits). Refused before the backup.
	if state.agentType == "pipeline" {
		if err := pipelinelimits.Check(updatedInstructions); err != nil {
			return internalApplicationBadRequest(err.Error())
		}
		if err := repos.CheckHTTPActionOperations(ctx, tx, projectID, updatedInstructions); err != nil {
			if refusal := pipelinelimits.Refusal(err); refusal != nil {
				return internalApplicationBadRequest(refusal.Message)
			}
			return internalApplicationExecution{}, fmt.Errorf("check http action operations: %w", err)
		}
		if err := repos.CheckDBActionOperations(ctx, tx, projectID, updatedInstructions); err != nil {
			if refusal := pipelinelimits.Refusal(err); refusal != nil {
				return internalApplicationBadRequest(refusal.Message)
			}
			return internalApplicationExecution{}, fmt.Errorf("check db action operations: %w", err)
		}
		// FU-244: and the same composition check as the REST write.
		if refused, err := refuseInternalComposition(ctx, tx, schema, applicationID, versionID, "", updatedInstructions, true); refused != nil || err != nil {
			return *refused, err
		}
	}

	backup, err := cloneInternalVersion(ctx, tx, schema, projectID, state, actorID, time.Now().UTC())
	if err != nil {
		return internalApplicationExecution{}, fmt.Errorf("clone internal application version: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		UPDATE %s.application_versions
		SET instructions = $1, author_id = $2
		WHERE application_id = $3 AND id = $4`, schema),
		updatedInstructions, actorID, applicationID, versionID); err != nil {
		return internalApplicationExecution{}, fmt.Errorf("patch internal application instructions: %w", err)
	}
	updated, err := readInternalVersion(ctx, tx, schema, applicationID, versionID, false)
	if err != nil {
		return internalApplicationExecution{}, fmt.Errorf("read patched internal application version: %w", err)
	}
	response, err := internalVersionResponse(ctx, tx, schema, updated, backup)
	if err != nil {
		return internalApplicationExecution{}, fmt.Errorf("build internal instruction patch response: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return internalApplicationExecution{}, fmt.Errorf("commit internal instruction patch: %w", err)
	}
	return jsonExecution(http.StatusCreated, response)
}

type internalVersionUpdate struct {
	setClauses []string
	values     []any
	variables  []any
	tags       []any
	hasVars    bool
	hasTags    bool
	toolLinks  []internalToolLink
}

// internalToolLink is one entry of the `tools` argument: a toolkit of the
// project to link to the version. selected is the JSON list of tool names the
// version may use, or nil to leave an existing selection alone.
type internalToolLink struct {
	toolkitID objectids.ToolkitID
	selected  []byte
}

func parseInternalVersionUpdate(
	arguments map[string]any,
	state internalVersionState,
) (internalVersionUpdate, *internalApplicationExecution) {
	allowed := map[string]bool{
		"project_id": true, "application_id": true, "version_id": true,
		"name": true, "agent_type": true, "welcome_message": true,
		"llm_settings": true, "conversation_starters": true, "variables": true,
		"tags": true, "meta": true, "pipeline_settings": true, "notes": true,
		"instructions": true, "tools": true,
	}
	for name := range arguments {
		if !allowed[name] {
			problem, _ := internalApplicationBadRequest("unsupported update field: " + name)
			return internalVersionUpdate{}, &problem
		}
	}
	if requested, present := arguments["instructions"]; present {
		text, stringValue := requested.(string)
		if requested != nil && (!stringValue || (text != "" && text != state.instructions)) {
			problem, _ := internalApplicationConflict(
				"Internal MCP instruction changes must use the safe instructions patch tool. " +
					"Read the version again, then patch it using instructions_sha256.",
			)
			return internalVersionUpdate{}, &problem
		}
	}

	update := internalVersionUpdate{}
	appendValue := func(column string, value any) {
		update.values = append(update.values, value)
		update.setClauses = append(update.setClauses, fmt.Sprintf("%s = $%d", column, len(update.values)))
	}
	appendJSON := func(column string, value any) *internalApplicationExecution {
		encoded, err := json.Marshal(value)
		if err != nil {
			problem, _ := internalApplicationBadRequest(column + " is not valid JSON")
			return &problem
		}
		update.values = append(update.values, encoded)
		update.setClauses = append(update.setClauses, fmt.Sprintf("%s = $%d::jsonb", column, len(update.values)))
		return nil
	}

	if raw, present := arguments["name"]; present {
		name, ok := raw.(string)
		if !ok || strings.TrimSpace(name) == "" {
			problem, _ := internalApplicationBadRequest("name must not be empty")
			return internalVersionUpdate{}, &problem
		}
		if state.name == "base" && name != "base" {
			problem, _ := internalApplicationConflict("You cannot change the name of the base version")
			return internalVersionUpdate{}, &problem
		}
		appendValue("name", name)
	}
	if raw, present := arguments["agent_type"]; present {
		agentType, ok := raw.(string)
		if !ok || (!validInternalAgentType(agentType) && agentType != state.agentType) {
			problem, _ := internalApplicationBadRequest(agenttype.Message(fmt.Sprint(raw)))
			return internalVersionUpdate{}, &problem
		}
		if normalized, accepted := agenttype.Normalize(agentType); accepted {
			agentType = normalized
			// The caller's map too: the kind-switch checks below read it.
			arguments["agent_type"] = normalized
		}
		appendValue("agent_type", agentType)
	}
	if raw, present := arguments["welcome_message"]; present {
		value, ok := raw.(string)
		if !ok {
			problem, _ := internalApplicationBadRequest("welcome_message must be a string")
			return internalVersionUpdate{}, &problem
		}
		appendValue("welcome_message", value)
	}
	if raw, present := arguments["llm_settings"]; present && raw != nil {
		if _, ok := raw.(map[string]any); !ok {
			problem, _ := internalApplicationBadRequest("llm_settings must be an object")
			return internalVersionUpdate{}, &problem
		}
		if problem := appendJSON("llm_settings", raw); problem != nil {
			return internalVersionUpdate{}, problem
		}
	}
	if raw, present := arguments["conversation_starters"]; present && raw != nil {
		values, ok := raw.([]any)
		if !ok || len(values) > 4 || !allNonEmptyStrings(values) {
			problem, _ := internalApplicationBadRequest("conversation_starters must contain at most four non-empty strings")
			return internalVersionUpdate{}, &problem
		}
		if problem := appendJSON("conversation_starters", values); problem != nil {
			return internalVersionUpdate{}, problem
		}
	}
	if raw, present := arguments["pipeline_settings"]; present && raw != nil {
		settings, ok := raw.(map[string]any)
		if !ok {
			problem, _ := internalApplicationBadRequest("pipeline_settings must be an object")
			return internalVersionUpdate{}, &problem
		}
		if _, hasTrigger := settings["trigger"]; !hasTrigger {
			if trigger, hadTrigger := state.pipelineSettings["trigger"]; hadTrigger {
				settings = cloneMap(settings)
				settings["trigger"] = trigger
			}
		}
		if problem := appendJSON("pipeline_settings", settings); problem != nil {
			return internalVersionUpdate{}, problem
		}
	}

	meta := state.meta
	metaChanged := false
	if raw, present := arguments["meta"]; present {
		if raw == nil {
			meta = map[string]any{}
		} else {
			var ok bool
			meta, ok = raw.(map[string]any)
			if !ok {
				problem, _ := internalApplicationBadRequest("meta must be an object")
				return internalVersionUpdate{}, &problem
			}
		}
		meta = cloneMap(meta)
		metaChanged = true
	}
	if raw, present := arguments["notes"]; present {
		if !metaChanged {
			meta = cloneMap(state.meta)
		}
		if raw == nil {
			delete(meta, "notes")
		} else {
			notes, ok := raw.(string)
			if !ok || len(notes) > 1000 {
				problem, _ := internalApplicationBadRequest("notes must contain at most 1000 characters")
				return internalVersionUpdate{}, &problem
			}
			meta["notes"] = notes
		}
		metaChanged = true
	}
	// ADR-0043 (#1500): the meta that this update stores gets the checks of
	// the REST version save. A meta.citations or an output contract that the
	// worker cannot admit was stored as is, and every chat turn of the agent
	// then failed. A switch to a pipeline also checks the stored meta: a
	// pipeline cannot have a meta output contract.
	agentType := state.agentType
	if requested, _ := arguments["agent_type"].(string); requested != "" {
		agentType = requested
	}
	if metaChanged {
		if err := citations.Check(meta); err != nil {
			problem, _ := internalApplicationBadRequest(err.Error())
			return internalVersionUpdate{}, &problem
		}
		// ADR-0050 decision 3 (#1613): the tool envelope.
		if err := toolenvelope.Check(meta); err != nil {
			problem, _ := internalApplicationBadRequest(err.Error())
			return internalVersionUpdate{}, &problem
		}
		// ADR-0050 decision 2 (#1618): the heartbeat block.
		if err := proactivity.Check(meta); err != nil {
			problem, _ := internalApplicationBadRequest(err.Error())
			return internalVersionUpdate{}, &problem
		}
		// ADR-0073: the modules kept ready are a list of module names.
		if err := keepready.Check(meta); err != nil {
			problem, _ := internalApplicationBadRequest(err.Error())
			return internalVersionUpdate{}, &problem
		}
	}
	if metaChanged || agentType != state.agentType {
		if err := outputcontract.CheckMeta(agentType, meta); err != nil {
			problem, _ := internalApplicationBadRequest(err.Error())
			return internalVersionUpdate{}, &problem
		}
	}
	if metaChanged {
		// ADR-0050 amendment 3, decision 8: "Use project skills" changes only
		// in the agent editor's audited save, so this write keeps the stored
		// value whatever its meta says.
		keepProjectSkillsSetting(meta, state.meta)
		// ADR-0080: Auto-discovery changes only through its own route.
		discoveryoff.Keep(meta, state.meta)
		// ADR-0073: a meta without keep_ready_modules (an older builder or
		// client) keeps the stored list; an explicit empty list clears it.
		keepReadyModulesSetting(meta, state.meta)
		// #3751: no Code sandbox switch where the deployment has no sandbox.
		internaltools.DropUnavailable(meta)
		if problem := appendJSON("meta", meta); problem != nil {
			return internalVersionUpdate{}, problem
		}
	}

	if raw, present := arguments["variables"]; present && raw != nil {
		values, ok := raw.([]any)
		if !ok || !validInternalVariables(values) {
			problem, _ := internalApplicationBadRequest("variables must contain objects with unique non-empty names and string values")
			return internalVersionUpdate{}, &problem
		}
		update.variables, update.hasVars = values, true
	}
	if raw, present := arguments["tags"]; present && raw != nil {
		values, ok := raw.([]any)
		if !ok || !validInternalTags(values) {
			problem, _ := internalApplicationBadRequest("tags must contain objects with unique non-empty names and optional object data")
			return internalVersionUpdate{}, &problem
		}
		update.tags, update.hasTags = values, true
	}
	if raw, present := arguments["tools"]; present && raw != nil {
		links, problem := parseInternalToolLinks(raw)
		if problem != nil {
			return internalVersionUpdate{}, problem
		}
		update.toolLinks = links
	}
	if len(update.setClauses) == 0 && !update.hasVars && !update.hasTags && len(update.toolLinks) == 0 {
		problem, _ := internalApplicationBadRequest("at least one non-instruction field is required")
		return internalVersionUpdate{}, &problem
	}
	return update, nil
}

func applyInternalVersionUpdate(
	ctx context.Context,
	tx pgx.Tx,
	schema string,
	state internalVersionState,
	actorID objectids.UserID,
	update internalVersionUpdate,
) error {
	update.values = append(update.values, actorID, state.applicationID, state.id)
	update.setClauses = append(update.setClauses, fmt.Sprintf("author_id = $%d", len(update.values)-2))
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		UPDATE %s.application_versions SET %s
		WHERE application_id = $%d AND id = $%d`,
		schema, strings.Join(update.setClauses, ", "), len(update.values)-1, len(update.values)), update.values...); err != nil {
		return err
	}
	if update.hasVars {
		if err := replaceInternalVariables(ctx, tx, schema, state.id, update.variables); err != nil {
			return err
		}
	}
	if update.hasTags {
		if err := replaceInternalTags(ctx, tx, schema, state.id, update.tags); err != nil {
			return err
		}
	}
	for _, link := range update.toolLinks {
		if err := toolrelation.Attach(ctx, tx, schema, state.id, state.applicationID, toolrelation.EntityType, link.toolkitID, link.selected, nil); err != nil {
			return err
		}
	}
	return nil
}

// parseInternalToolLinks reads the `tools` argument. It adds links only; a
// toolkit named twice is one link, the later selected_tools winning.
func parseInternalToolLinks(raw any) ([]internalToolLink, *internalApplicationExecution) {
	invalid := func(message string) ([]internalToolLink, *internalApplicationExecution) {
		problem, _ := internalApplicationBadRequest(message)
		return nil, &problem
	}
	entries, ok := raw.([]any)
	if !ok || len(entries) > maxInternalVersionToolLinks {
		return invalid(fmt.Sprintf("tools must be a list of at most %d entries like {\"toolkit_id\": \"<toolkit id>\"}", maxInternalVersionToolLinks))
	}
	var links []internalToolLink
	position := map[objectids.ToolkitID]int{}
	for _, entry := range entries {
		item, ok := entry.(map[string]any)
		if !ok {
			return invalid("each tools entry must be an object like {\"toolkit_id\": \"<toolkit id>\"}; to link another agent use patch_elitea_core_application_relation")
		}
		for name := range item {
			if name != "toolkit_id" && name != "selected_tools" {
				return invalid("unsupported tools entry field: " + name + "; accepted are toolkit_id and selected_tools")
			}
		}
		id, err := requiredIDArgument(item, "toolkit_id")
		if err != nil {
			return invalid("tools entry: " + err.Error())
		}
		toolkitID, ok := objectids.Param[objectids.ToolkitID](id)
		if !ok {
			return invalid("tools entry: toolkit_id must be a toolkit id (a GUID)")
		}
		link := internalToolLink{toolkitID: toolkitID}
		if rawSelected, present := item["selected_tools"]; present && rawSelected != nil {
			names, ok := rawSelected.([]any)
			if !ok {
				return invalid("selected_tools must be a list of tool names")
			}
			for _, name := range names {
				if text, ok := name.(string); !ok || strings.TrimSpace(text) == "" {
					return invalid("selected_tools must be a list of non-empty tool names")
				}
			}
			link.selected, _ = json.Marshal(names)
		}
		if at, seen := position[toolkitID]; seen {
			// A later entry that gives no selection keeps the earlier one.
			if link.selected == nil {
				link.selected = links[at].selected
			}
			links[at] = link
			continue
		}
		position[toolkitID] = len(links)
		links = append(links, link)
	}
	return links, nil
}

// refuseUnknownToolkits answers a 400 naming every toolkit of the request that
// is not a toolkit of this project. Nothing has been written when it does.
func refuseUnknownToolkits(ctx context.Context, tx pgx.Tx, schema string, links []internalToolLink) (*internalApplicationExecution, error) {
	if len(links) == 0 {
		return nil, nil
	}
	ids := make([]objectids.ToolkitID, 0, len(links))
	for _, link := range links {
		ids = append(ids, link.toolkitID)
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT id FROM %s.elitea_tools WHERE id = ANY($1) FOR SHARE`, schema), ids)
	if err != nil {
		return nil, fmt.Errorf("check toolkits: %w", err)
	}
	found := map[objectids.ToolkitID]bool{}
	for rows.Next() {
		var id objectids.ToolkitID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan toolkit: %w", err)
		}
		found[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read toolkits: %w", err)
	}
	var missing []string
	for _, id := range ids {
		if !found[id] {
			missing = append(missing, id.String())
		}
	}
	if len(missing) == 0 {
		return nil, nil
	}
	refusal, _ := internalApplicationBadRequest("toolkit " + strings.Join(missing, ", ") +
		" is not a toolkit of this project, so nothing was changed. Read the toolkits with get_elitea_core_tools.")
	return &refusal, nil
}

func lockInternalVersion(
	ctx context.Context,
	tx pgx.Tx,
	schema string,
	applicationID objectids.ApplicationID,
	versionID objectids.ApplicationVersionID,
) (internalVersionState, error) {
	return readInternalVersion(ctx, tx, schema, applicationID, versionID, true)
}

func readInternalVersion(
	ctx context.Context,
	tx pgx.Tx,
	schema string,
	applicationID objectids.ApplicationID,
	versionID objectids.ApplicationVersionID,
	lock bool,
) (internalVersionState, error) {
	query := fmt.Sprintf(`
		SELECT v.id, v.application_id, v.name, v.status, v.author_id, v.created_at,
		       v.agent_type, COALESCE(v.instructions, ''), COALESCE(v.welcome_message, ''),
		       COALESCE(v.llm_settings::text, '{}'), COALESCE(v.conversation_starters::text, '[]'),
		       COALESCE(v.meta::text, '{}'), COALESCE(v.pipeline_settings::text, '{}')
		FROM %s.application_versions v
		JOIN %s.applications a ON a.id = v.application_id
		WHERE v.application_id = $1 AND v.id = $2
		  AND COALESCE(a.meta->>'system', '') = ''`, schema, schema)
	if lock {
		query += " FOR UPDATE OF v"
	}
	var state internalVersionState
	var llmSettings, conversationStarters, meta, pipelineSettings string
	err := tx.QueryRow(ctx, query, applicationID, versionID).Scan(
		&state.id, &state.applicationID, &state.name, &state.status, &state.authorID, &state.createdAt,
		&state.agentType, &state.instructions, &state.welcomeMessage,
		&llmSettings, &conversationStarters, &meta, &pipelineSettings,
	)
	if err != nil {
		return internalVersionState{}, err
	}
	if err := json.Unmarshal([]byte(llmSettings), &state.llmSettings); err != nil {
		return internalVersionState{}, err
	}
	if err := json.Unmarshal([]byte(conversationStarters), &state.conversationStarters); err != nil {
		return internalVersionState{}, err
	}
	if err := json.Unmarshal([]byte(meta), &state.meta); err != nil {
		return internalVersionState{}, err
	}
	if err := json.Unmarshal([]byte(pipelineSettings), &state.pipelineSettings); err != nil {
		return internalVersionState{}, err
	}
	return state, nil
}

func cloneInternalVersion(
	ctx context.Context,
	tx pgx.Tx,
	schema string,
	projectID objectids.ProjectID,
	source internalVersionState,
	actorID objectids.UserID,
	now time.Time,
) (internalVersionBackup, error) {
	backup := internalVersionBackup{name: internalBackupName(source.id, now)}
	err := tx.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO %s.application_versions
			(application_id, name, status, author_id, llm_settings, instructions,
			 conversation_starters, welcome_message, agent_type, meta, pipeline_settings, soul, avatar_pack,
			 shared_owner_id, shared_id, created_at)
		SELECT application_id, $2, 'draft', $3, llm_settings, instructions,
		       conversation_starters, welcome_message, agent_type, meta, pipeline_settings, soul, avatar_pack,
		       NULL, NULL, now() AT TIME ZONE 'UTC'
		FROM %s.application_versions
		WHERE application_id = $1 AND id = $4
		RETURNING id`, schema, schema), source.applicationID, backup.name, actorID, source.id).Scan(&backup.id)
	if err != nil {
		return internalVersionBackup{}, err
	}
	statements := []string{
		fmt.Sprintf(`INSERT INTO %s.application_variables (application_version_id, name, value, created_at)
			SELECT $2, name, value, now() AT TIME ZONE 'UTC' FROM %s.application_variables WHERE application_version_id = $1`, schema, schema),
		fmt.Sprintf(`INSERT INTO %s.application_version_tag_association (version_id, tag_id)
			SELECT $2, tag_id FROM %s.application_version_tag_association WHERE version_id = $1`, schema, schema),
		fmt.Sprintf(`INSERT INTO %s.entity_skill_mapping
			(entity_version_id, entity_type, skill_id, skill_version_id, created_at)
			SELECT $2, entity_type, skill_id, skill_version_id, now() AT TIME ZONE 'UTC'
			FROM %s.entity_skill_mapping WHERE entity_version_id = $1`, schema, schema),
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement, source.id, backup.id); err != nil {
			return internalVersionBackup{}, err
		}
	}

	schemaName, err := tenantschema.Name(projectID.String())
	if err != nil {
		return internalVersionBackup{}, err
	}
	var toolMappingHasEntityID bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = $1 AND table_name = 'entity_tool_mapping' AND column_name = 'entity_id'
		)`, schemaName).Scan(&toolMappingHasEntityID); err != nil {
		return internalVersionBackup{}, err
	}
	toolCopy := fmt.Sprintf(`INSERT INTO %s.entity_tool_mapping
		(entity_version_id, entity_type, tool_id, selected_tools, keep_ready, created_at)
		SELECT $2, entity_type, tool_id, selected_tools, keep_ready, now() AT TIME ZONE 'UTC'
		FROM %s.entity_tool_mapping WHERE entity_version_id = $1 ORDER BY id`, schema, schema)
	if toolMappingHasEntityID {
		toolCopy = fmt.Sprintf(`INSERT INTO %s.entity_tool_mapping
			(entity_version_id, entity_id, entity_type, tool_id, selected_tools, keep_ready, created_at)
			SELECT $2, entity_id, entity_type, tool_id, selected_tools, keep_ready, now() AT TIME ZONE 'UTC'
			FROM %s.entity_tool_mapping WHERE entity_version_id = $1 ORDER BY id`, schema, schema)
	}
	if _, err := tx.Exec(ctx, toolCopy, source.id, backup.id); err != nil {
		return internalVersionBackup{}, err
	}

	var legacyApplicationTools bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, schemaName+".application_tools").Scan(&legacyApplicationTools); err != nil {
		return internalVersionBackup{}, err
	}
	if legacyApplicationTools {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.application_tools
				(application_version_id, type, name, description, settings)
			SELECT $2, type, name, description, settings
			FROM %s.application_tools WHERE application_version_id = $1`, schema, schema), source.id, backup.id); err != nil {
			return internalVersionBackup{}, err
		}
	}
	return backup, nil
}

func replaceInternalVariables(
	ctx context.Context,
	tx pgx.Tx,
	schema string,
	versionID objectids.ApplicationVersionID,
	variables []any,
) error {
	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`DELETE FROM %s.application_variables WHERE application_version_id = $1`, schema), versionID); err != nil {
		return err
	}
	for _, raw := range variables {
		entry := raw.(map[string]any)
		name := strings.TrimSpace(entry["name"].(string))
		value, _ := entry["value"].(string)
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.application_variables (application_version_id, name, value, created_at)
			VALUES ($1, $2, $3, now() AT TIME ZONE 'UTC')`, schema), versionID, name, value); err != nil {
			return err
		}
	}
	return nil
}

func replaceInternalTags(
	ctx context.Context,
	tx pgx.Tx,
	schema string,
	versionID objectids.ApplicationVersionID,
	tags []any,
) error {
	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`DELETE FROM %s.application_version_tag_association WHERE version_id = $1`, schema), versionID); err != nil {
		return err
	}
	for _, raw := range tags {
		name, data := internalTag(raw)
		encoded, err := json.Marshal(data)
		if err != nil {
			return err
		}
		var tagID objectids.ObjectID
		if err := tx.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.tags (name, data) VALUES ($1, $2::jsonb)
			ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
			RETURNING id`, schema), name, encoded).Scan(&tagID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.application_version_tag_association (version_id, tag_id)
			VALUES ($1, $2)`, schema), versionID, tagID); err != nil {
			return err
		}
	}
	return nil
}

func internalVersionResponse(
	ctx context.Context,
	tx pgx.Tx,
	schema string,
	state internalVersionState,
	backup internalVersionBackup,
) (map[string]any, error) {
	variables := make([]map[string]any, 0)
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT name, COALESCE(value, '') FROM %s.application_variables
		WHERE application_version_id = $1 ORDER BY id`, schema), state.id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			rows.Close()
			return nil, err
		}
		variables = append(variables, map[string]any{"name": name, "value": value})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	tags := make([]map[string]any, 0)
	rows, err = tx.Query(ctx, fmt.Sprintf(`
		SELECT tag.id, tag.name, COALESCE(tag.data::text, 'null')
		FROM %s.application_version_tag_association association
		JOIN %s.tags tag ON tag.id = association.tag_id
		WHERE association.version_id = $1 ORDER BY tag.name`, schema, schema), state.id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id objectids.ObjectID
		var name, dataText string
		if err := rows.Scan(&id, &name, &dataText); err != nil {
			rows.Close()
			return nil, err
		}
		var data any
		if err := json.Unmarshal([]byte(dataText), &data); err != nil {
			rows.Close()
			return nil, err
		}
		tags = append(tags, map[string]any{"id": id, "name": name, "data": data})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	return map[string]any{
		"id":                    state.id.String(),
		"application_id":        state.applicationID.String(),
		"name":                  state.name,
		"status":                state.status,
		"author_id":             state.authorID.String(),
		"created_at":            state.createdAt,
		"agent_type":            state.agentType,
		"instructions":          state.instructions,
		"instructions_sha256":   instructionsSHA256(state.instructions),
		"welcome_message":       state.welcomeMessage,
		"llm_settings":          state.llmSettings,
		"conversation_starters": state.conversationStarters,
		"meta":                  state.meta,
		"pipeline_settings":     state.pipelineSettings,
		"variables":             variables,
		"tags":                  tags,
		"mcp_backup_version":    map[string]any{"id": backup.id, "name": backup.name},
	}, nil
}

func typedApplicationVersionIDs(arguments map[string]any) (objectids.ApplicationID, objectids.ApplicationVersionID, error) {
	application, version, err := applicationVersionIDs(arguments)
	if err != nil {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, err
	}
	applicationID, applicationOK := objectids.Param[objectids.ApplicationID](application)
	versionID, versionOK := objectids.Param[objectids.ApplicationVersionID](version)
	if !applicationOK || !versionOK {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, errors.New("application_id and version_id must be ids (GUIDs)")
	}
	return applicationID, versionID, nil
}

func validInternalAgentType(value string) bool {
	_, ok := agenttype.Normalize(value)
	return ok
}

// refuseInternalComposition answers the 400 a write whose result breaks a
// composition bound gets (FU-244), the same body as the REST relation route.
func refuseInternalComposition(ctx context.Context, tx pgx.Tx, schema string, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID,
	agentType, instructions string, instructionsWritten bool,
) (*internalApplicationExecution, error) {
	err := repos.CheckVersionComposition(ctx, tx, schema, applicationID, versionID, agentType, instructions, instructionsWritten)
	var refusal *apierr.APIError
	if errors.As(err, &refusal) && refusal.Code == applicationcomposition.Code {
		refused, encodeErr := jsonExecution(http.StatusBadRequest, map[string]any{"error": refusal.Message, "code": refusal.Code})
		return &refused, encodeErr
	}
	if err != nil {
		return &internalApplicationExecution{}, fmt.Errorf("internal application composition: %w", err)
	}
	return nil, nil
}

func internalApplicationBadRequest(message string) (internalApplicationExecution, error) {
	return jsonExecution(http.StatusBadRequest, map[string]any{"error": message})
}

func internalApplicationConflict(message string) (internalApplicationExecution, error) {
	return jsonExecution(http.StatusConflict, map[string]any{"error": message})
}

func internalApplicationNotFound() (internalApplicationExecution, error) {
	return jsonExecution(http.StatusNotFound, map[string]any{"error": "Application version not found"})
}

func instructionsSHA256(instructions string) string {
	return pipelinedraft.InstructionsSHA256(instructions)
}

func internalBackupName(versionID objectids.ApplicationVersionID, now time.Time) string {
	now = now.UTC()
	timestamp := now.Format("20060102T150405") + fmt.Sprintf("%06d", now.Nanosecond()/1000) + "Z"
	return fmt.Sprintf("mcp-backup-%s-%s", versionID, timestamp)
}

func isHex(value string) bool {
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') && (char < 'A' || char > 'F') {
			return false
		}
	}
	return true
}

func isUniqueViolation(err error) bool {
	var pgError *pgconn.PgError
	return errors.As(err, &pgError) && pgError.Code == "23505"
}

func allNonEmptyStrings(values []any) bool {
	for _, value := range values {
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return false
		}
	}
	return true
}

func validInternalVariables(values []any) bool {
	seen := make(map[string]struct{}, len(values))
	for _, raw := range values {
		entry, ok := raw.(map[string]any)
		if !ok {
			return false
		}
		name, _ := entry["name"].(string)
		name = strings.TrimSpace(name)
		_, valueIsString := entry["value"].(string)
		if !valueIsString {
			return false
		}
		if name == "" {
			return false
		}
		if _, duplicate := seen[name]; duplicate {
			return false
		}
		seen[name] = struct{}{}
	}
	return true
}

func validInternalTags(values []any) bool {
	seen := make(map[string]struct{}, len(values))
	for _, raw := range values {
		entry, ok := raw.(map[string]any)
		if !ok {
			return false
		}
		name, _ := entry["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			return false
		}
		if data, present := entry["data"]; present && data != nil {
			if _, ok := data.(map[string]any); !ok {
				return false
			}
		}
		if id, present := entry["id"]; present && id != nil {
			if _, ok := idArg(id); !ok {
				return false
			}
		}
		if _, duplicate := seen[name]; duplicate {
			return false
		}
		seen[name] = struct{}{}
	}
	return true
}

func internalTag(raw any) (string, any) {
	entry := raw.(map[string]any)
	name, _ := entry["name"].(string)
	return strings.TrimSpace(name), entry["data"]
}

func cloneMap(source map[string]any) map[string]any {
	clone := make(map[string]any, len(source))
	for key, value := range source {
		clone[key] = value
	}
	return clone
}

// keepProjectSkillsSetting puts the stored "Use project skills" back into a
// meta this path writes whole: the stored value, or no key when the version
// had none.
func keepProjectSkillsSetting(meta, stored map[string]any) {
	if value, present := stored[projectskills.MetaKey]; present {
		meta[projectskills.MetaKey] = value
		return
	}
	delete(meta, projectskills.MetaKey)
}

// keepReadyModulesSetting puts the stored modules kept ready back into a meta
// this path writes whole, when the meta does not state them. A list the meta
// states, an empty one included, is the author's choice and is kept.
func keepReadyModulesSetting(meta, stored map[string]any) {
	if raw, stated := meta[keepready.MetaKey]; stated && raw != nil {
		return
	}
	if value, present := stored[keepready.MetaKey]; present {
		meta[keepready.MetaKey] = value
		return
	}
	delete(meta, keepready.MetaKey)
}
