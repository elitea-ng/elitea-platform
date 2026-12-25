package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/entitylimits"
)

const (
	maxAddOrUpdateNodesResponseChars = 1480
	maxLookupPageSize                = 100
	maxLookupPages                   = 20
	maxRunPipelineOutputRunes        = 16 * 1024
)

func (h *Handler) executeGetPipelineDocs(actorPermissions []string, args map[string]any) (internalApplicationExecution, error) {
	if !hasAllPermissions(actorPermissions, "models.applications.applications.list") {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions for get_pipeline_docs"})
	}
	topic, _ := args["topic"].(string)
	doc, ok := lookupPipelineDoc(topic)
	if !ok {
		return jsonExecution(http.StatusNotFound, map[string]any{
			"error":            fmt.Sprintf("unknown pipeline doc topic %q", topic),
			"available_topics": availablePipelineDocTopics(),
		})
	}
	return jsonExecution(http.StatusOK, doc)
}

func (h *Handler) executeDraftPipelineInit(
	ctx context.Context,
	projectID objectids.ProjectID, actorID objectids.UserID,
	actorPermissions []string,
	args map[string]any,
) (internalApplicationExecution, error) {
	if h.pipelineDrafts == nil {
		return internalApplicationExecution{}, errors.New("pipeline draft store unavailable")
	}
	if field, smuggled := ContainsCredentialMaterial(args); smuggled {
		return jsonExecution(http.StatusForbidden, map[string]any{
			"status":  "refused",
			"code":    ErrCodeCredentialsViaForm,
			"field":   field,
			"message": "Credentials are entered by the user in the credential form (use {{secret.NAME}} references), never passed as raw arguments.",
		})
	}

	appID, hasAppID := idArg(args["application_id"])
	verID, _ := idArg(args["version_id"])
	if hasAppID {
		if !hasAllPermissions(actorPermissions, "models.applications.application.details", "models.applications.version.update") {
			return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions to clone pipeline into draft"})
		}
	} else if !hasAllPermissions(actorPermissions, "models.applications.applications.create") {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions to initialize pipeline draft"})
	}

	name, _ := args["name"].(string)
	name = strings.TrimSpace(name)
	description, _ := args["description"].(string)
	description = strings.TrimSpace(description)
	trigger, _ := args["trigger"].(string)
	if trigger == "" {
		trigger = "chat"
	}
	if trigger != "chat" && trigger != "schedule" && trigger != "webhook" {
		return internalNotificationBadRequest("trigger must be one of chat, schedule, webhook")
	}

	var doc *PipelineDraftDoc
	var (
		appIDPtr *objectids.ApplicationID
		verIDPtr *objectids.ApplicationVersionID
	)

	if hasAppID {
		snap, status, err := h.readBuilderState(ctx, projectID, actorID, "pipeline", appID, verID, "")
		if err != nil {
			return internalApplicationExecution{}, err
		}
		if status != http.StatusOK {
			return jsonExecution(status, snap.ErrorBody)
		}
		if agentType, _ := snap.State["agent_type"].(string); agentType != "" && agentType != "pipeline" {
			return jsonExecution(http.StatusBadRequest, map[string]any{
				"status":  "invalid",
				"message": fmt.Sprintf("application %s is of agent_type %q, not pipeline", appID, agentType),
			})
		}
		existingName, _ := snap.State["name"].(string)
		existingDesc, _ := snap.State["description"].(string)
		if name == "" {
			name = existingName
		}
		if description == "" {
			description = existingDesc
		}
		instr, _ := snap.State["instructions"].(string)
		parsedDoc, parseErr := parseYAMLIntoDraftDoc(name, description, trigger, instr)
		if parseErr != nil {
			return jsonExecution(http.StatusBadRequest, map[string]any{
				"status":  "invalid",
				"message": parseErr.Error(),
			})
		}
		parsedDoc.BaseRawSHA = snap.RawSHA
		if ps, ok := snap.State["pipeline_settings"].(map[string]any); ok {
			parsedDoc.PipelineSettings = ps
		}
		doc = parsedDoc
		appIDPtr = applicationIDPtr(snap.EntityID)
		verIDPtr = applicationVersionPtr(snap.VersionID)
	} else {
		if name == "" {
			return internalNotificationBadRequest("name is required")
		}
		doc = &PipelineDraftDoc{
			Name:        name,
			Description: description,
			Trigger:     trigger,
			State:       map[string]any{},
			Nodes:       []map[string]any{},
		}
	}

	if len(doc.Name) > entitylimits.MaxNameLength {
		return internalNotificationBadRequest(fmt.Sprintf("name exceeds maximum %d characters", entitylimits.MaxNameLength))
	}
	if len(doc.Description) > entitylimits.MaxDescriptionLength {
		return internalNotificationBadRequest(fmt.Sprintf("description exceeds maximum %d characters", entitylimits.MaxDescriptionLength))
	}

	if rawState, ok := args["state"].(map[string]any); ok {
		mergedState := make(map[string]any, len(doc.State)+len(rawState))
		for k, v := range doc.State {
			mergedState[k] = v
		}
		for k, v := range rawState {
			mergedState[k] = v
		}
		_, _, issues := validatePipelineStateMap(mergedState)
		if len(issues) > 0 {
			return jsonExecution(http.StatusBadRequest, map[string]any{
				"status": "invalid",
				"errors": issues,
			})
		}
		doc.State = mergedState
	}

	docBytes, err := json.Marshal(doc)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	now := time.Now().UTC()
	_, _ = h.pipelineDrafts.SweepExpired(ctx, projectID, now, pipelineDraftSweepBatchSize)

	sess, err := h.pipelineDrafts.Create(ctx, PipelineDraftSession{
		ID:            uuid.NewString(),
		ProjectID:     projectID,
		UserID:        actorID,
		Revision:      1,
		DocJSON:       docBytes,
		TriggerType:   doc.Trigger,
		ApplicationID: appIDPtr,
		VersionID:     verIDPtr,
		CreatedAt:     now,
		UpdatedAt:     now,
		ExpiresAt:     now.Add(PipelineDraftTTL),
	})
	if err != nil {
		if errors.Is(err, ErrDraftTooLarge) {
			return jsonExecution(http.StatusBadRequest, map[string]any{"status": "invalid", "message": err.Error()})
		}
		return internalApplicationExecution{}, err
	}

	stateKeys := make([]string, 0, len(doc.State))
	for k := range doc.State {
		stateKeys = append(stateKeys, k)
	}
	slices.Sort(stateKeys)

	return jsonExecution(http.StatusOK, map[string]any{
		"draft_id":    sess.ID,
		"revision":    sess.Revision,
		"trigger":     sess.TriggerType,
		"state_keys":  stateKeys,
		"node_count":  len(doc.Nodes),
		"entry_point": doc.EntryPoint,
		"expires_at":  sess.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

func canMutatePipelineDraft(actorPermissions []string, sess *PipelineDraftSession) bool {
	if sess.ApplicationID != nil && sess.ApplicationID.Valid() {
		return hasAllPermissions(actorPermissions, "models.applications.version.update")
	}
	return hasAllPermissions(actorPermissions, "models.applications.applications.create") ||
		hasAllPermissions(actorPermissions, "models.applications.version.update")
}

func (h *Handler) executeAddOrUpdateNodes(
	ctx context.Context,
	projectID objectids.ProjectID, actorID objectids.UserID,
	actorPermissions []string,
	args map[string]any,
) (internalApplicationExecution, error) {
	if h.pipelineDrafts == nil {
		return internalApplicationExecution{}, errors.New("pipeline draft store unavailable")
	}
	if field, smuggled := ContainsCredentialMaterial(args); smuggled {
		return jsonExecution(http.StatusForbidden, map[string]any{
			"status":  "refused",
			"code":    ErrCodeCredentialsViaForm,
			"field":   field,
			"message": "Credentials are entered by the user in the credential form (use {{secret.NAME}} references), never passed as raw arguments.",
		})
	}

	draftID, _ := args["draft_id"].(string)
	expectedRev64, okRev := integerArg(args["expected_revision"])
	if !okRev || expectedRev64 < 1 {
		return internalNotificationBadRequest("expected_revision must be a positive integer")
	}
	rawBatch, ok := args["nodes"].([]any)
	if !ok || len(rawBatch) == 0 {
		return internalNotificationBadRequest("nodes must be a non-empty array")
	}
	if len(rawBatch) > maxBatchNodesPerCall {
		return jsonExecution(http.StatusBadRequest, map[string]any{
			"status":  "invalid",
			"message": fmt.Sprintf("at most %d nodes may be added or updated per call (got %d)", maxBatchNodesPerCall, len(rawBatch)),
		})
	}

	now := time.Now().UTC()
	sess, err := h.pipelineDrafts.Get(ctx, projectID, actorID, draftID, now)
	if err != nil {
		return draftStoreErrorExecution(err)
	}
	if !canMutatePipelineDraft(actorPermissions, sess) {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions to modify pipeline draft"})
	}
	if sess.Revision != int(expectedRev64) {
		return jsonExecution(http.StatusConflict, map[string]any{
			"status":           "conflict",
			"message":          "Draft revision mismatch; re-check current revision and retry.",
			"current_revision": sess.Revision,
		})
	}

	var doc PipelineDraftDoc
	if err := json.Unmarshal(sess.DocJSON, &doc); err != nil {
		return internalApplicationExecution{}, err
	}

	// Build candidate node list atomically without mutating sess until validated.
	candidateNodes := make([]map[string]any, 0, len(doc.Nodes)+len(rawBatch))
	indexByID := make(map[string]int, len(doc.Nodes)+len(rawBatch))
	for _, existing := range doc.Nodes {
		cp := normalizeYAMLMap(existing)
		id, _ := cp["id"].(string)
		indexByID[id] = len(candidateNodes)
		candidateNodes = append(candidateNodes, cp)
	}

	admittedSet := make(map[string]struct{}, len(pipelinelimits.AdmittedNodeTypes()))
	for _, nt := range pipelinelimits.AdmittedNodeTypes() {
		admittedSet[nt] = struct{}{}
	}

	stateTypes, stateReducers, _ := validatePipelineStateMap(doc.State)
	knownVars := make(map[string]string, len(stateTypes)+len(builtInStateChannels))
	for k, v := range builtInStateChannels {
		knownVars[k] = v
	}
	for k, v := range stateTypes {
		knownVars[k] = v
	}

	appliedIDs := make([]string, 0, len(rawBatch))
	var batchErrors []string
	var batchWarnings []string

	// Upsert nodes into candidateNodes first so cross-references within a batch resolve.
	batchMap := make([]map[string]any, 0, len(rawBatch))
	for idx, rawItem := range rawBatch {
		nodeObj, isMap := rawItem.(map[string]any)
		if !isMap {
			batchErrors = append(batchErrors, fmt.Sprintf("nodes[%d]: must be an object", idx))
			continue
		}
		cp := normalizeYAMLMap(nodeObj)
		nodeID, _ := cp["id"].(string)
		if !pipelinelimits.ValidGraphID(nodeID) {
			batchErrors = append(batchErrors, fmt.Sprintf("nodes[%d]: invalid id %q", idx, nodeID))
			continue
		}
		nodeType, _ := cp["type"].(string)
		if _, ok := admittedSet[nodeType]; !ok {
			batchErrors = append(batchErrors, fmt.Sprintf("node %q: unsupported node type %q", nodeID, nodeType))
			continue
		}
		if (sess.TriggerType == "schedule" || sess.TriggerType == "webhook") && (nodeType == "hitl" || nodeType == "printer") {
			batchErrors = append(batchErrors, fmt.Sprintf("node %q: %s nodes are not allowed on %s pipelines", nodeID, nodeType, sess.TriggerType))
			continue
		}
		if nodeType == "printer" {
			batchWarnings = append(batchWarnings, fmt.Sprintf("node %q: 'printer' is deprecated; prefer hitl or state output", nodeID))
		}

		if existingIdx, exists := indexByID[nodeID]; exists {
			candidateNodes[existingIdx] = cp
		} else {
			indexByID[nodeID] = len(candidateNodes)
			candidateNodes = append(candidateNodes, cp)
		}
		batchMap = append(batchMap, cp)
		appliedIDs = append(appliedIDs, nodeID)
	}

	if len(candidateNodes) > pipelinelimits.MaxNodes {
		batchErrors = append(batchErrors, pipelinelimits.ErrTooManyNodes.Error())
	}

	if len(batchErrors) == 0 {
		// Validate node shapes, Jinja2, {var}, settings, HTTP/DB bounds, and referenced project resources.
		allNodesMap := make(map[string]map[string]any, len(candidateNodes))
		mapWorkerLocals := map[string]map[string]bool{}
		fanoutOwned := map[string]bool{}
		for _, n := range candidateNodes {
			id, _ := n["id"].(string)
			allNodesMap[id] = n
			nt, _ := n["type"].(string)
			switch nt {
			case "map":
				if w, _ := n["worker"].(string); w != "" {
					fanoutOwned[w] = true
					if mapWorkerLocals[w] == nil {
						mapWorkerLocals[w] = map[string]bool{}
					}
					if itemK, _ := n["item"].(string); itemK != "" {
						mapWorkerLocals[w][itemK] = true
					}
					if idxK, _ := n["index"].(string); idxK != "" {
						mapWorkerLocals[w][idxK] = true
					}
				}
			case "parallel":
				if branches, ok := n["branches"].([]any); ok {
					for _, b := range branches {
						if bm, ok := b.(map[string]any); ok {
							if target, _ := bm["node"].(string); target != "" {
								fanoutOwned[target] = true
							}
						}
					}
				}
			}
		}

		for _, n := range batchMap {
			id, _ := n["id"].(string)
			nt, _ := n["type"].(string)
			localVars := make(map[string]string, len(knownVars)+2)
			for k, v := range knownVars {
				localVars[k] = v
			}
			for extra := range mapWorkerLocals[id] {
				localVars[extra] = "any"
			}

			// Allow edges (`transition`, `routes`, `worker`, `branches`) to be connected later in connect_edges
			// if omitted, EXCEPT still validate them if supplied.
			tempReport := PipelineValidationReport{OK: true}
			validateSingleNodeSemantics(id, nt, n, allNodesMap, fanoutOwned[id], localVars, stateReducers, doc.Name, sess.ApplicationID, true, &tempReport)
			for _, iss := range tempReport.Errors {
				batchErrors = append(batchErrors, iss.Message)
			}

			// Verify referenced toolkit_name / agent tool against actual project resources (fail-closed + paginated).
			if nt == "toolkit" || nt == "mcp" {
				tkName, _ := n["toolkit_name"].(string)
				if tkName != "" && (h.internalToolkits != nil || h.pool != nil) {
					exists, tkErr := h.verifyProjectToolkitExists(ctx, projectID, actorID, tkName)
					if tkErr != nil {
						batchErrors = append(batchErrors, fmt.Sprintf("node %q could not verify toolkit_name %q: %v", id, tkName, tkErr))
					} else if !exists {
						batchErrors = append(batchErrors, fmt.Sprintf("node %q references unknown toolkit_name %q; call builder_find('toolkit') first", id, tkName))
					}
				}
			}
			if nt == "agent" {
				toolAlias, _ := n["tool"].(string)
				if toolAlias != "" && h.internalApplications != nil {
					exists, appErr := h.verifyProjectApplicationExists(ctx, projectID, actorID, toolAlias)
					if appErr != nil {
						batchErrors = append(batchErrors, fmt.Sprintf("node %q could not verify agent/pipeline %q: %v", id, toolAlias, appErr))
					} else if !exists {
						batchErrors = append(batchErrors, fmt.Sprintf("node %q references unknown agent/pipeline %q; call builder_find('agent'|'pipeline') first", id, toolAlias))
					}
				}
			}
		}
	}

	// Render candidate YAML and enforce pipelinelimits (node_settings, http_nodes, db_nodes, map/parallel, expansion).
	doc.Nodes = candidateNodes
	if len(batchErrors) == 0 {
		candidateYAML, renderErr := doc.RenderCanonicalYAML()
		if renderErr != nil {
			batchErrors = append(batchErrors, renderErr.Error())
		} else if limitErr := pipelinelimits.Check(candidateYAML); limitErr != nil {
			batchErrors = append(batchErrors, limitErr.Error())
		} else if h.pool != nil {
			// Verify HTTP/DB rules against project rules if pool is wired.
			valReport := ValidatePipelineYAML(ctx, h.pool, projectID, sess.ApplicationID, sess.VersionID, doc.Name, doc.Trigger, candidateYAML)
			for _, iss := range valReport.Errors {
				if iss.Rule == "R_HTTP_RULE" || iss.Rule == "R_DB_RULE" {
					batchErrors = append(batchErrors, iss.Message)
				}
			}
		}
	}

	if len(batchErrors) > 0 {
		return boundedInvalidNodeBatchResponse(batchErrors, batchWarnings)
	}

	nextDocBytes, err := json.Marshal(&doc)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	updatedSess, err := h.pipelineDrafts.CompareAndSwap(ctx, projectID, actorID, draftID, int(expectedRev64), nextDocBytes, now)
	if err != nil {
		return draftStoreErrorExecution(err)
	}

	resp := map[string]any{
		"draft_id":         updatedSess.ID,
		"revision":         updatedSess.Revision,
		"applied_node_ids": appliedIDs,
		"total_nodes":      len(doc.Nodes),
		"warnings":         boundedStringsList(batchWarnings, 4, 160),
		"errors":           []string{},
	}
	return jsonExecution(http.StatusOK, resp)
}

// idFromResponse reads the id a create answered with (a GUID text).
func idFromResponse(value any) (objectids.ObjectID, bool) {
	return idArg(value)
}

func extractCreatedVersionID(body map[string]any) objectids.ObjectID {
	if vd, ok := body["version_details"].(map[string]any); ok {
		if id, ok := idFromResponse(vd["id"]); ok {
			return id
		}
	}
	if versions, ok := body["versions"].([]any); ok && len(versions) > 0 {
		if first, ok := versions[0].(map[string]any); ok {
			if id, ok := idFromResponse(first["id"]); ok {
				return id
			}
		}
	}
	if id, ok := idFromResponse(body["default_version_id"]); ok {
		return id
	}
	return objectids.ObjectID{}
}

func boundedInvalidNodeBatchResponse(errs, warns []string) (internalApplicationExecution, error) {
	msg := strings.Join(boundedStringsList(errs, 6, 180), "; ")
	if len(msg) > maxAddOrUpdateNodesResponseChars-250 {
		msg = truncateUTF8(msg, maxAddOrUpdateNodesResponseChars-250)
	}
	return jsonExecution(http.StatusBadRequest, map[string]any{
		"status":   "invalid",
		"message":  msg,
		"errors":   boundedStringsList(errs, 6, 180),
		"warnings": boundedStringsList(warns, 4, 140),
	})
}

func boundedStringsList(in []string, maxItems, maxRunes int) []string {
	if len(in) == 0 {
		return []string{}
	}
	limit := min(len(in), maxItems)
	out := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		out = append(out, truncateUTF8(in[i], maxRunes))
	}
	return out
}

func (h *Handler) verifyProjectToolkitExists(ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, tkName string) (bool, error) {
	rows, err := h.findToolkitsPage(ctx, projectID, actorID, tkName, maxLookupPageSize, 0, true)
	if err != nil {
		return false, err
	}
	if projectToolkitExists(tkName, rows) {
		return true, nil
	}
	seen := make(map[string]struct{}, maxLookupPageSize)
	for p := 0; p < maxLookupPages; p++ {
		page, pageErr := h.findToolkitsPage(ctx, projectID, actorID, "", maxLookupPageSize, p*maxLookupPageSize, true)
		if pageErr != nil {
			return false, pageErr
		}
		if projectToolkitExists(tkName, page) {
			return true, nil
		}
		newRows := 0
		for _, row := range page {
			key := fmt.Sprintf("%v|%v", row["id"], row["name"])
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				newRows++
			}
		}
		if len(page) < maxLookupPageSize || newRows == 0 {
			break
		}
	}
	return false, nil
}

func (h *Handler) verifyProjectApplicationExists(ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, alias string) (bool, error) {
	for _, entityType := range []string{"agent", "pipeline"} {
		rows, err := h.findApplicationsPage(ctx, projectID, actorID, entityType, alias, maxLookupPageSize, 0, true)
		if err != nil {
			return false, err
		}
		if projectApplicationExists(alias, rows) {
			return true, nil
		}
		seen := make(map[string]struct{}, maxLookupPageSize)
		for p := 0; p < maxLookupPages; p++ {
			page, pageErr := h.findApplicationsPage(ctx, projectID, actorID, entityType, "", maxLookupPageSize, p*maxLookupPageSize, true)
			if pageErr != nil {
				return false, pageErr
			}
			if projectApplicationExists(alias, page) {
				return true, nil
			}
			newRows := 0
			for _, row := range page {
				key := fmt.Sprintf("%v|%v", row["id"], row["name"])
				if _, dup := seen[key]; !dup {
					seen[key] = struct{}{}
					newRows++
				}
			}
			if len(page) < maxLookupPageSize || newRows == 0 {
				break
			}
		}
	}
	return false, nil
}

func projectToolkitExists(toolkitName string, toolkits []map[string]any) bool {
	targetKey := normalizeLegacyKey(toolkitName)
	for _, tk := range toolkits {
		name, _ := tk["name"].(string)
		if name == toolkitName || (targetKey != "" && normalizeLegacyKey(name) == targetKey) {
			return true
		}
		if idVal, ok := idArg(tk["id"]); ok && idVal.String() == toolkitName {
			return true
		}
	}
	return false
}

func projectApplicationExists(alias string, apps []map[string]any) bool {
	for _, app := range apps {
		if name, _ := app["name"].(string); name == alias {
			return true
		}
		if idVal, ok := idArg(app["id"]); ok && idVal.String() == alias {
			return true
		}
	}
	return false
}

func normalizeLegacyKey(v string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(v) {
		if r == '_' || r == ' ' || r == '\t' || r == '\n' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (h *Handler) executeConnectEdges(
	ctx context.Context,
	projectID objectids.ProjectID, actorID objectids.UserID,
	actorPermissions []string,
	args map[string]any,
) (internalApplicationExecution, error) {
	if h.pipelineDrafts == nil {
		return internalApplicationExecution{}, errors.New("pipeline draft store unavailable")
	}
	if field, smuggled := ContainsCredentialMaterial(args); smuggled {
		return jsonExecution(http.StatusForbidden, map[string]any{
			"status":  "refused",
			"code":    ErrCodeCredentialsViaForm,
			"field":   field,
			"message": "Credentials are entered by the user in the credential form (use {{secret.NAME}} references), never passed to connect_edges.",
		})
	}
	draftID, _ := args["draft_id"].(string)
	expectedRev64, okRev := integerArg(args["expected_revision"])
	if !okRev || expectedRev64 < 1 {
		return internalNotificationBadRequest("expected_revision must be a positive integer")
	}
	entryPoint, _ := args["entry_point"].(string)
	if !pipelinelimits.ValidGraphID(entryPoint) {
		return internalNotificationBadRequest("entry_point must be a valid node identifier")
	}
	rawEdges, ok := args["edges"].([]any)
	if !ok {
		return internalNotificationBadRequest("edges must be an array")
	}

	now := time.Now().UTC()
	sess, err := h.pipelineDrafts.Get(ctx, projectID, actorID, draftID, now)
	if err != nil {
		return draftStoreErrorExecution(err)
	}
	if !canMutatePipelineDraft(actorPermissions, sess) {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions to connect pipeline edges"})
	}
	if sess.Revision != int(expectedRev64) {
		return jsonExecution(http.StatusConflict, map[string]any{
			"status":           "conflict",
			"message":          "Draft revision mismatch; re-check current revision and retry.",
			"current_revision": sess.Revision,
		})
	}

	var doc PipelineDraftDoc
	if err := json.Unmarshal(sess.DocJSON, &doc); err != nil {
		return internalApplicationExecution{}, err
	}

	nodeMap := make(map[string]map[string]any, len(doc.Nodes))
	for i := range doc.Nodes {
		doc.Nodes[i] = normalizeYAMLMap(doc.Nodes[i])
		id, _ := doc.Nodes[i]["id"].(string)
		nodeMap[id] = doc.Nodes[i]
	}

	if nodeMap[entryPoint] == nil {
		return jsonExecution(http.StatusBadRequest, map[string]any{
			"status":  "invalid",
			"message": fmt.Sprintf("entry_point %q does not exist in draft nodes", entryPoint),
		})
	}

	for idx, rawEdge := range rawEdges {
		edge, isMap := rawEdge.(map[string]any)
		if !isMap {
			return internalNotificationBadRequest(fmt.Sprintf("edges[%d] must be an object", idx))
		}
		fromID, _ := edge["from"].(string)
		toID, _ := edge["to"].(string)
		kind, _ := edge["kind"].(string)
		routeKey, _ := edge["route_key"].(string)

		fromNode := nodeMap[fromID]
		if fromNode == nil {
			return jsonExecution(http.StatusBadRequest, map[string]any{
				"status":  "invalid",
				"message": fmt.Sprintf("edge[%d]: source node %q does not exist", idx, fromID),
			})
		}
		if toID != "END" && nodeMap[toID] == nil {
			return jsonExecution(http.StatusBadRequest, map[string]any{
				"status":  "invalid",
				"message": fmt.Sprintf("edge[%d]: target node %q does not exist", idx, toID),
			})
		}
		fromType, _ := fromNode["type"].(string)

		switch kind {
		case "transition":
			if fromType == "decision" || fromType == "router" || fromType == "hitl" {
				return jsonExecution(http.StatusBadRequest, map[string]any{
					"status":  "invalid",
					"message": fmt.Sprintf("node %q (%s) uses kind='route' or 'default_output', not 'transition'", fromID, fromType),
				})
			}
			fromNode["transition"] = toID
		case "route":
			switch fromType {
			case "decision":
				fromNode["nodes"] = appendUniqueString(fromNode["nodes"], toID)
			case "router":
				fromNode["routes"] = appendUniqueString(fromNode["routes"], toID)
			case "hitl":
				if routeKey == "" {
					return jsonExecution(http.StatusBadRequest, map[string]any{
						"status":  "invalid",
						"message": fmt.Sprintf("hitl node %q route requires route_key (approve|reject|edit|cancel)", fromID),
					})
				}
				routesMap, _ := fromNode["routes"].(map[string]any)
				if routesMap == nil {
					routesMap = map[string]any{}
				}
				routesMap[routeKey] = toID
				fromNode["routes"] = routesMap
			default:
				return jsonExecution(http.StatusBadRequest, map[string]any{
					"status":  "invalid",
					"message": fmt.Sprintf("node %q (%s) does not support kind='route'", fromID, fromType),
				})
			}
		case "default_output":
			if fromType != "decision" && fromType != "router" {
				return jsonExecution(http.StatusBadRequest, map[string]any{
					"status":  "invalid",
					"message": fmt.Sprintf("node %q (%s) does not support default_output", fromID, fromType),
				})
			}
			fromNode["default_output"] = toID
		case "parallel_branches":
			if fromType != "parallel" {
				return jsonExecution(http.StatusBadRequest, map[string]any{
					"status":  "invalid",
					"message": fmt.Sprintf("node %q (%s) does not support parallel_branches", fromID, fromType),
				})
			}
			if toID == "END" {
				return jsonExecution(http.StatusBadRequest, map[string]any{
					"status":  "invalid",
					"message": "parallel branch target cannot be END",
				})
			}
			if targetType, _ := nodeMap[toID]["type"].(string); targetType == "parallel" {
				return jsonExecution(http.StatusBadRequest, map[string]any{
					"status":  "invalid",
					"message": fmt.Sprintf("parallel node %q cannot nest parallel node %q as a branch", fromID, toID),
				})
			}
			branchID := routeKey
			if branchID == "" {
				branchID = toID
			}
			branches, _ := fromNode["branches"].([]any)
			replaced := false
			for i, b := range branches {
				if bm, ok := b.(map[string]any); ok && bm["id"] == branchID {
					branches[i] = map[string]any{"id": branchID, "node": toID}
					replaced = true
					break
				}
			}
			if !replaced {
				branches = append(branches, map[string]any{"id": branchID, "node": toID})
			}
			fromNode["branches"] = branches
		case "map_worker":
			if fromType != "map" {
				return jsonExecution(http.StatusBadRequest, map[string]any{
					"status":  "invalid",
					"message": fmt.Sprintf("node %q (%s) does not support map_worker", fromID, fromType),
				})
			}
			if toID == "END" {
				return jsonExecution(http.StatusBadRequest, map[string]any{
					"status":  "invalid",
					"message": "map worker target cannot be END",
				})
			}
			if targetType, _ := nodeMap[toID]["type"].(string); targetType == "parallel" {
				return jsonExecution(http.StatusBadRequest, map[string]any{
					"status":  "invalid",
					"message": fmt.Sprintf("map node %q cannot run parallel node %q as a worker", fromID, toID),
				})
			}
			fromNode["worker"] = toID
		default:
			return internalNotificationBadRequest(fmt.Sprintf("unsupported edge kind %q", kind))
		}
	}

	doc.EntryPoint = entryPoint
	fanoutOwned := computeFanoutOwnedMap(doc.Nodes)
	if fanoutOwned[entryPoint] {
		return jsonExecution(http.StatusBadRequest, map[string]any{
			"status":  "invalid",
			"message": fmt.Sprintf("entry_point %q cannot be owned as a Parallel branch or Map worker", entryPoint),
		})
	}

	candidateYAML, err := doc.RenderCanonicalYAML()
	if err != nil {
		return jsonExecution(http.StatusBadRequest, map[string]any{"status": "invalid", "message": err.Error()})
	}
	if err := pipelinelimits.Check(candidateYAML); err != nil {
		return jsonExecution(http.StatusBadRequest, map[string]any{"status": "invalid", "message": err.Error()})
	}

	nextDocBytes, err := json.Marshal(&doc)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	updatedSess, err := h.pipelineDrafts.CompareAndSwap(ctx, projectID, actorID, draftID, int(expectedRev64), nextDocBytes, now)
	if err != nil {
		return draftStoreErrorExecution(err)
	}

	topo := computePipelineTopology(entryPoint, nodeMap, fanoutOwned)
	return jsonExecution(http.StatusOK, map[string]any{
		"draft_id":         updatedSess.ID,
		"revision":         updatedSess.Revision,
		"topology_summary": topo,
	})
}

func appendUniqueString(raw any, target string) []any {
	existing, _ := raw.([]any)
	for _, v := range existing {
		if s, _ := v.(string); s == target {
			return existing
		}
	}
	return append(existing, target)
}

func computeFanoutOwnedMap(nodes []map[string]any) map[string]bool {
	owned := map[string]bool{}
	for _, n := range nodes {
		nt, _ := n["type"].(string)
		switch nt {
		case "parallel":
			if branches, ok := n["branches"].([]any); ok {
				for _, b := range branches {
					if bm, ok := b.(map[string]any); ok {
						if target, _ := bm["node"].(string); target != "" {
							owned[target] = true
						}
					}
				}
			}
		case "map":
			if w, _ := n["worker"].(string); w != "" {
				owned[w] = true
			}
		}
	}
	return owned
}

func (h *Handler) executeValidatePipelineYAML(
	ctx context.Context,
	projectID objectids.ProjectID, actorID objectids.UserID,
	actorPermissions []string,
	args map[string]any,
) (internalApplicationExecution, error) {
	if !hasAllPermissions(actorPermissions, "models.applications.application.details") {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions to validate pipeline"})
	}
	if field, smuggled := ContainsCredentialMaterial(args); smuggled {
		return jsonExecution(http.StatusForbidden, map[string]any{
			"status":  "refused",
			"code":    ErrCodeCredentialsViaForm,
			"field":   field,
			"message": "Credentials are entered by the user in the credential form (use {{secret.NAME}} references), never passed as raw arguments.",
		})
	}

	draftID, hasDraft := args["draft_id"].(string)
	rawYAML, hasYAML := args["yaml"].(string)
	if (hasDraft && draftID != "" && hasYAML && rawYAML != "") || ((!hasDraft || draftID == "") && (!hasYAML || rawYAML == "")) {
		return internalNotificationBadRequest("provide exactly one of draft_id or yaml")
	}

	var (
		yamlText    string
		triggerType = "chat"
		draftName   string
		appID       *objectids.ApplicationID
		verID       *objectids.ApplicationVersionID
	)

	if hasDraft && draftID != "" {
		if h.pipelineDrafts == nil {
			return internalApplicationExecution{}, errors.New("pipeline draft store unavailable")
		}
		sess, err := h.pipelineDrafts.Get(ctx, projectID, actorID, draftID, time.Now().UTC())
		if err != nil {
			return draftStoreErrorExecution(err)
		}
		var doc PipelineDraftDoc
		if err := json.Unmarshal(sess.DocJSON, &doc); err != nil {
			return internalApplicationExecution{}, err
		}
		rendered, err := doc.RenderCanonicalYAML()
		if err != nil {
			return jsonExecution(http.StatusBadRequest, map[string]any{"status": "invalid", "message": err.Error()})
		}
		yamlText = rendered
		triggerType = sess.TriggerType
		draftName = doc.Name
		appID = sess.ApplicationID
		verID = sess.VersionID
	} else {
		yamlText = rawYAML
	}

	report := ValidatePipelineYAML(ctx, h.pool, projectID, appID, verID, draftName, triggerType, yamlText)
	return jsonExecution(http.StatusOK, report)
}

func (h *Handler) executeSavePipeline(
	ctx context.Context,
	projectID objectids.ProjectID, actorID objectids.UserID,
	actorPermissions []string,
	args map[string]any,
) (internalApplicationExecution, error) {
	if h.pipelineDrafts == nil {
		return internalApplicationExecution{}, errors.New("pipeline draft store unavailable")
	}
	if h.builderChangesets == nil {
		return internalApplicationExecution{}, errors.New("builder changeset store unavailable")
	}
	if h.internalApplications == nil {
		return internalApplicationExecution{}, errors.New("internal application executor unavailable")
	}

	draftID, _ := args["draft_id"].(string)
	expectedRev64, okRev := integerArg(args["expected_revision"])
	if !okRev || expectedRev64 < 1 {
		return internalNotificationBadRequest("expected_revision must be a positive integer")
	}
	mode, _ := args["mode"].(string)
	var requiredPerm string
	switch mode {
	case "create":
		requiredPerm = "models.applications.applications.create"
	case "update_draft":
		requiredPerm = "models.applications.version.update"
	case "new_version":
		requiredPerm = "models.applications.versions.create"
	default:
		return internalNotificationBadRequest("mode must be one of create, update_draft, new_version")
	}
	if !hasAllPermissions(actorPermissions, requiredPerm) {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions to save pipeline"})
	}
	if allowed, err := h.hasPermissionsForActor(ctx, projectID, actorID, requiredPerm); err != nil || !allowed {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions inside save_pipeline"})
	}

	now := time.Now().UTC()
	sess, err := h.pipelineDrafts.Get(ctx, projectID, actorID, draftID, now)
	if err != nil {
		return draftStoreErrorExecution(err)
	}
	if sess.Revision != int(expectedRev64) {
		return jsonExecution(http.StatusConflict, map[string]any{
			"status":           "conflict",
			"message":          "Draft revision mismatch; re-check current revision and retry.",
			"current_revision": sess.Revision,
		})
	}

	var doc PipelineDraftDoc
	if err := json.Unmarshal(sess.DocJSON, &doc); err != nil {
		return internalApplicationExecution{}, err
	}
	if field, smuggled := ContainsCredentialMaterial(doc); smuggled {
		return jsonExecution(http.StatusForbidden, map[string]any{
			"status":  "refused",
			"code":    ErrCodeCredentialsViaForm,
			"field":   field,
			"message": "Credentials are entered by the user in the credential form (use {{secret.NAME}} references), never saved via draft.",
		})
	}

	targetAppID, _ := idArg(args["application_id"])
	if !targetAppID.Valid() && sess.ApplicationID != nil {
		targetAppID = objectids.ObjectID(*sess.ApplicationID)
	}
	targetVerID, _ := idArg(args["version_id"])
	if !targetVerID.Valid() && sess.VersionID != nil {
		targetVerID = objectids.ObjectID(*sess.VersionID)
	}
	if (mode == "update_draft" || mode == "new_version") && !targetAppID.Valid() {
		return internalNotificationBadRequest("application_id is required for update_draft and new_version")
	}

	renderedYAML, err := doc.RenderCanonicalYAML()
	if err != nil {
		return jsonExecution(http.StatusBadRequest, map[string]any{"status": "invalid", "message": err.Error()})
	}
	var (
		appIDPtr *objectids.ApplicationID
		verIDPtr *objectids.ApplicationVersionID
	)
	if targetAppID.Valid() {
		typed := objectids.ApplicationID(targetAppID)
		appIDPtr = &typed
	}
	if targetVerID.Valid() {
		typed := objectids.ApplicationVersionID(targetVerID)
		verIDPtr = &typed
	}

	report := ValidatePipelineYAML(ctx, h.pool, projectID, appIDPtr, verIDPtr, doc.Name, sess.TriggerType, renderedYAML)
	if !report.OK {
		return jsonExecution(http.StatusBadRequest, map[string]any{
			"status":  "invalid",
			"message": "pipeline failed validation before save",
			"errors":  report.Errors,
		})
	}

	// Stage and claim a durable BuilderChangeset to link save_pipeline to the builder_changesets audit trail.
	afterState := map[string]any{
		"name":         doc.Name,
		"description":  doc.Description,
		"agent_type":   "pipeline",
		"instructions": renderedYAML,
		"mode":         mode,
		"draft_id":     sess.ID,
	}
	var beforeState map[string]any
	var rawSHA string
	var snapEntityID *objectids.ObjectID
	var snapVersionID *entityVersionID

	if mode == "update_draft" || mode == "new_version" {
		snap, status, err := h.readBuilderState(ctx, projectID, actorID, "pipeline", targetAppID, targetVerID, "")
		if err != nil {
			return internalApplicationExecution{}, err
		}
		if status != http.StatusOK {
			return jsonExecution(status, snap.ErrorBody)
		}
		if agentType, _ := snap.State["agent_type"].(string); agentType != "" && agentType != "pipeline" {
			return jsonExecution(http.StatusBadRequest, map[string]any{
				"status":  "invalid",
				"message": fmt.Sprintf("application %s is of agent_type %q, not pipeline", targetAppID, agentType),
			})
		}
		if mode == "update_draft" {
			beforeState = snap.State
			rawSHA = snap.RawSHA
			if doc.BaseRawSHA != "" && rawSHA != "" && !strings.EqualFold(doc.BaseRawSHA, rawSHA) {
				return jsonExecution(http.StatusConflict, map[string]any{
					"status":           "conflict",
					"message":          "Target pipeline instructions changed externally since draft init.",
					"current_revision": snap.Revision,
				})
			}
			snapEntityID = snap.EntityID
			snapVersionID = snap.VersionID
			if snapVersionID == nil {
				return internalNotificationBadRequest("could not resolve target version_id")
			}
		} else {
			snapEntityID = entityIDPtr(appIDPtr)
			snapVersionID = entityVersionPtr(verIDPtr)
		}
	} else if appIDPtr != nil {
		snapEntityID = entityIDPtr(appIDPtr)
		snapVersionID = entityVersionPtr(verIDPtr)
	}

	// Pre-mutation atomic CAS on draft session serializes concurrent save_pipeline calls on expected_revision.
	claimedSess, casClaimErr := h.pipelineDrafts.CompareAndSwap(ctx, projectID, actorID, sess.ID, int(expectedRev64), sess.DocJSON, now)
	if casClaimErr != nil {
		return draftStoreErrorExecution(casClaimErr)
	}
	sess = claimedSess

	beforeRaw, _ := json.Marshal(beforeState)
	afterRaw, _ := json.Marshal(afterState)
	fp, err := computeBuilderFingerprint("pipeline", "save_"+mode, snapEntityID, snapVersionID, beforeRaw, afterRaw)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	var cs BuilderChangeset
	if existingCS, findErr := h.builderChangesets.FindPendingByFingerprint(ctx, projectID, actorID, fp, now); findErr == nil && existingCS != nil {
		cs = *existingCS
	} else {
		csID, err := newChangesetID()
		if err != nil {
			return internalApplicationExecution{}, err
		}
		cs, err = h.builderChangesets.Put(ctx, BuilderChangeset{
			ID:          csID,
			ProjectID:   projectID,
			UserID:      actorID,
			Fingerprint: fp,
			EntityType:  "pipeline",
			Op:          "save_" + mode,
			EntityID:    snapEntityID,
			VersionID:   snapVersionID,
			BeforeJSON:  beforeRaw,
			AfterJSON:   afterRaw,
			RawSHA:      rawSHA,
			CreatedAt:   now,
			ExpiresAt:   now.Add(BuilderChangesetTTL),
		})
		if err != nil {
			return internalApplicationExecution{}, err
		}
	}
	claimed, err := h.builderChangesets.ClaimApply(ctx, projectID, actorID, cs.ID, now)
	if err != nil {
		return internalApplicationExecution{}, err
	}

	var (
		saveRes         internalApplicationExecution
		savedAppID      objectids.ObjectID
		savedVerID      objectids.ObjectID
		backupVersionID any
		mutated         bool
	)

	actorStr := actorID.String()
	execCtx := auth.ContextWithUser(ctx, auth.User{ID: actorStr, UserID: actorStr})

	switch mode {
	case "create":
		verPayload := map[string]any{
			"name":         "base",
			"agent_type":   "pipeline",
			"instructions": renderedYAML,
		}
		if len(doc.PipelineSettings) > 0 {
			verPayload["pipeline_settings"] = doc.PipelineSettings
		}
		saveRes, err = h.internalApplications.Execute(execCtx, projectID, actorID, internalCreateApplication, map[string]any{
			"name":        doc.Name,
			"description": doc.Description,
			"type":        "pipeline",
			"versions":    []any{verPayload},
		})
		if err == nil && saveRes.status >= http.StatusOK && saveRes.status < http.StatusBadRequest {
			mutated = true
			var body map[string]any
			if json.Unmarshal(saveRes.body, &body) == nil {
				savedAppID, _ = idFromResponse(body["id"])
				savedVerID = extractCreatedVersionID(body)
			}
		}

	case "update_draft":
		expectedSHA := rawSHA
		if expectedSHA == "" {
			prevInstr, _ := beforeState["instructions"].(string)
			expectedSHA = instructionsSHA256(prevInstr)
		}
		saveRes, err = h.internalApplications.Execute(execCtx, projectID, actorID, internalPatchInstructions, map[string]any{
			"application_id":               snapEntityID.String(),
			"version_id":                   snapVersionID.String(),
			"expected_instructions_sha256": expectedSHA,
			"replacement":                  renderedYAML,
			"replace_all":                  true,
		})
		if err == nil && saveRes.status >= http.StatusOK && saveRes.status < http.StatusBadRequest {
			mutated = true
			savedAppID = *snapEntityID
			savedVerID = *snapVersionID
			var body map[string]any
			if json.Unmarshal(saveRes.body, &body) == nil {
				backupVersionID = body["backup_version_id"]
			}
		}

	case "new_version":
		verName, _ := args["version_name"].(string)
		verName = strings.TrimSpace(verName)
		if verName == "" {
			verName = "draft-" + strconv.FormatInt(now.Unix(), 10)
		}
		createVerArgs := map[string]any{
			"application_id": targetAppID.String(),
			"name":           verName,
			"agent_type":     "pipeline",
			"instructions":   renderedYAML,
		}
		if len(doc.PipelineSettings) > 0 {
			createVerArgs["pipeline_settings"] = doc.PipelineSettings
		}
		saveRes, err = h.internalApplications.Execute(execCtx, projectID, actorID, internalCreateVersion, createVerArgs)
		if err == nil && saveRes.status >= http.StatusOK && saveRes.status < http.StatusBadRequest {
			mutated = true
			savedAppID = targetAppID
			var body map[string]any
			if json.Unmarshal(saveRes.body, &body) == nil {
				savedVerID, _ = idFromResponse(body["id"])
			}
		}
	}

	if err != nil || saveRes.status >= http.StatusBadRequest {
		if mutated {
			_ = h.builderChangesets.CompleteApply(ctx, projectID, actorID, claimed.ID, claimed.ApplyingLeaseID, time.Now().UTC())
		} else {
			_ = h.builderChangesets.ReleaseClaim(ctx, projectID, actorID, claimed.ID, claimed.ApplyingLeaseID)
		}
		return saveRes, err
	}

	if err := h.builderChangesets.CompleteApply(ctx, projectID, actorID, claimed.ID, claimed.ApplyingLeaseID, time.Now().UTC()); err != nil {
		return internalApplicationExecution{}, err
	}

	if h.builderAudit != nil {
		h.builderAudit.Record(ctx, audit.Event{
			Timestamp:  time.Now().UTC(),
			UserGUID:   audit.UserGUID(actorID),
			ProjectID:  &projectID,
			EventType:  audit.EventTypeAPI,
			Action:     "builder_apply:pipeline:save_" + mode,
			EntityType: "pipeline",
			EntityGUID: audit.GUID(savedAppID),
			EntityName: doc.Name,
		})
	}

	// Persist BaseRawSHA and saved application_id/version_id onto pipeline_draft_sessions via CAS.
	var (
		savedAppPtr *objectids.ApplicationID
		savedVerPtr *objectids.ApplicationVersionID
	)
	if savedAppID.Valid() {
		v := objectids.ApplicationID(savedAppID)
		savedAppPtr = &v
	}
	if savedVerID.Valid() {
		v := objectids.ApplicationVersionID(savedVerID)
		savedVerPtr = &v
	}
	doc.BaseRawSHA = report.InstructionsSHA256
	updatedBytes, mErr := json.Marshal(&doc)
	if mErr != nil {
		return internalApplicationExecution{}, mErr
	}
	swapped, casErr := h.pipelineDrafts.CompareAndSwapWithTarget(
		ctx, projectID, actorID, sess.ID, sess.Revision, updatedBytes, savedAppPtr, savedVerPtr, time.Now().UTC(),
	)
	if casErr != nil {
		return draftStoreErrorExecution(casErr)
	}
	sess = swapped

	linkedAgents, linkWarnings := h.linkPipelineReferencedAgents(
		execCtx, projectID, actorID, actorPermissions, savedAppID, savedVerID, doc.Nodes,
	)

	resp := map[string]any{
		"status":              "saved",
		"mode":                mode,
		"changeset_id":        claimed.ID,
		"draft_id":            sess.ID,
		"draft_revision":      sess.Revision,
		"application_id":      savedAppID.String(),
		"version_id":          savedVerID.String(),
		"instructions_sha256": report.InstructionsSHA256,
	}
	if backupVersionID != nil {
		resp["backup_version_id"] = backupVersionID
	}
	if len(linkedAgents) > 0 {
		resp["linked_agents"] = linkedAgents
	}
	if len(linkWarnings) > 0 {
		resp["link_warnings"] = linkWarnings
	}
	return jsonExecution(http.StatusOK, resp)
}

func (h *Handler) linkPipelineReferencedAgents(
	ctx context.Context,
	projectID objectids.ProjectID, actorID objectids.UserID,
	actorPermissions []string,
	savedAppID, savedVerID objectids.ObjectID,
	nodes []map[string]any,
) ([]string, []string) {
	if !savedAppID.Valid() || !savedVerID.Valid() || h.internalApplications == nil {
		return nil, nil
	}
	aliasSet := make(map[string]struct{})
	for _, node := range nodes {
		nt, _ := node["type"].(string)
		if nt != "agent" {
			continue
		}
		if alias, _ := node["tool"].(string); strings.TrimSpace(alias) != "" {
			aliasSet[strings.TrimSpace(alias)] = struct{}{}
		}
	}
	if len(aliasSet) == 0 {
		return nil, nil
	}
	aliases := make([]string, 0, len(aliasSet))
	for alias := range aliasSet {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)

	const linkPerm = "models.applications.application_relation.patch"
	if !hasAllPermissions(actorPermissions, linkPerm) {
		return nil, []string{fmt.Sprintf("skipped linking agent node(s) %s: missing %s", strings.Join(aliases, ", "), linkPerm)}
	}
	if allowed, permErr := h.hasPermissionsForActor(ctx, projectID, actorID, linkPerm); permErr != nil || !allowed {
		return nil, []string{fmt.Sprintf("skipped linking agent node(s) %s: %s refused", strings.Join(aliases, ", "), linkPerm)}
	}

	var linked, warnings []string
	for _, alias := range aliases {
		childAppID, childVerID, alreadyLinked, lookupErr := h.resolveProjectAgentVersionForLink(ctx, projectID, objectids.ApplicationID(savedAppID), objectids.ApplicationVersionID(savedVerID), alias)
		if lookupErr != nil {
			warnings = append(warnings, truncateUTF8(fmt.Sprintf("failed resolving agent %q for linking: %v", alias, lookupErr), maxValidationMessageRunes))
			continue
		}
		if alreadyLinked {
			linked = append(linked, alias)
			continue
		}
		if !childAppID.Valid() || !childVerID.Valid() {
			warnings = append(warnings, truncateUTF8(fmt.Sprintf("referenced agent %q was not found in project to link", alias), maxValidationMessageRunes))
			continue
		}
		res, execErr := h.internalApplications.Execute(ctx, projectID, actorID, internalUpdateAgentRelation, map[string]any{
			"application_id":    childAppID.String(),
			"version_id":        childVerID.String(),
			"entity_id":         savedAppID.String(),
			"entity_version_id": savedVerID.String(),
			"has_relation":      true,
		})
		if execErr != nil || res.status >= http.StatusBadRequest {
			warnings = append(warnings, truncateUTF8(fmt.Sprintf("failed linking agent %q (app=%s ver=%s): status=%d err=%v", alias, childAppID, childVerID, res.status, execErr), maxValidationMessageRunes))
			continue
		}
		linked = append(linked, alias)
	}
	return linked, warnings
}

func (h *Handler) resolveProjectAgentVersionForLink(
	ctx context.Context,
	projectID objectids.ProjectID, parentAppID objectids.ApplicationID, parentVerID objectids.ApplicationVersionID,
	alias string,
) (objectids.ApplicationID, objectids.ApplicationVersionID, bool, error) {
	if h.pipelineAgentLookup != nil {
		return h.pipelineAgentLookup(ctx, projectID, parentAppID, parentVerID, alias)
	}
	if h.pool == nil {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, false, nil
	}
	schema, ok := projectSchema(projectID.String())
	if !ok {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, false, errors.New("invalid project id")
	}
	var marker int
	checkQ := fmt.Sprintf(`
		SELECT 1
		FROM %[1]s.entity_tool_mapping etm
		JOIN %[1]s.elitea_tools t ON t.id = etm.tool_id
		WHERE etm.entity_version_id = $1
		  AND etm.entity_type IN ('agent', 'application')
		  AND t.type = 'application'
		  AND t.name = $2
		LIMIT 1`, schema)
	err := h.pool.QueryRow(ctx, checkQ, parentVerID, alias).Scan(&marker)
	if err == nil {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, false, err
	}

	var (
		childAppID objectids.ApplicationID
		childVerID objectids.ApplicationVersionID
	)
	resolveQ := fmt.Sprintf(`
		SELECT a.id, v.id
		FROM %[1]s.applications a
		JOIN %[1]s.application_versions v ON v.application_id = a.id
		WHERE a.name = $1
		  AND a.id <> $2
		  AND COALESCE(a.meta->>'system', '') = ''
		ORDER BY (v.status = 'published') DESC, v.created_at DESC, v.id DESC
		LIMIT 1`, schema)
	err = h.pool.QueryRow(ctx, resolveQ, alias, parentAppID).Scan(&childAppID, &childVerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, false, nil
	}
	if err != nil {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, false, err
	}
	return childAppID, childVerID, false, nil
}

func (h *Handler) executeRunPipeline(
	r *http.Request,
	projectID objectids.ProjectID, actorID objectids.UserID,
	actorPermissions []string,
	args map[string]any,
) (internalApplicationExecution, error) {
	ctx := r.Context()
	if !hasAllPermissions(actorPermissions, "models.applications.application.details", runPermission) {
		return jsonExecution(http.StatusForbidden, map[string]any{"error": "insufficient permissions to run pipeline"})
	}
	if field, smuggled := ContainsCredentialMaterial(args); smuggled {
		return jsonExecution(http.StatusForbidden, map[string]any{
			"status":  "refused",
			"code":    ErrCodeCredentialsViaForm,
			"field":   field,
			"message": "Credentials are entered by the user in the credential form, never passed to run_pipeline.",
		})
	}

	appID, _ := idArg(args["application_id"])
	verID, _ := idArg(args["version_id"])
	if !appID.Valid() {
		if draftID, _ := args["draft_id"].(string); draftID != "" && h.pipelineDrafts != nil {
			sess, err := h.pipelineDrafts.Get(ctx, projectID, actorID, draftID, time.Now().UTC())
			if err != nil {
				return draftStoreErrorExecution(err)
			}
			if sess.ApplicationID != nil {
				appID = objectids.ObjectID(*sess.ApplicationID)
			}
			if !verID.Valid() && sess.VersionID != nil {
				verID = objectids.ObjectID(*sess.VersionID)
			}
		}
	}
	if !appID.Valid() {
		return jsonExecution(http.StatusBadRequest, map[string]any{
			"status":  "invalid",
			"message": "application_id is required (save draft via save_pipeline first)",
		})
	}

	snap, status, err := h.readBuilderState(ctx, projectID, actorID, "pipeline", appID, verID, "")
	if err != nil {
		return internalApplicationExecution{}, err
	}
	if status != http.StatusOK {
		return jsonExecution(status, snap.ErrorBody)
	}
	if snap.VersionID == nil || !snap.VersionID.Valid() {
		return jsonExecution(http.StatusBadRequest, map[string]any{
			"status":  "invalid",
			"message": "could not resolve saved pipeline version_id",
		})
	}
	if agentType, _ := snap.State["agent_type"].(string); agentType != "" && agentType != "pipeline" {
		return jsonExecution(http.StatusBadRequest, map[string]any{
			"status":  "invalid",
			"message": fmt.Sprintf("application %s is of agent_type %q, not pipeline", appID, agentType),
		})
	}
	if h.start == nil {
		return jsonExecution(http.StatusUnprocessableEntity, map[string]any{
			"status":  "unavailable",
			"message": ToolExecutionUnavailableReason,
		})
	}

	task, _ := args["task"].(string)
	task = strings.TrimSpace(task)
	if inputState, ok := args["input_state"].(map[string]any); ok && len(inputState) > 0 {
		encodedState, mErr := json.Marshal(inputState)
		if mErr == nil {
			if task == "" {
				task = string(encodedState)
			} else {
				task = task + "\n\ninput_state: " + string(encodedState)
			}
		}
	}
	if task == "" {
		return internalNotificationBadRequest("task or non-empty input_state is required")
	}

	appName, _ := snap.State["name"].(string)
	if appName == "" {
		appName = fmt.Sprintf("pipeline_%s", appID)
	}
	schema, ok := projectSchema(projectID.String())
	if !ok {
		return internalNotificationBadRequest("invalid project id")
	}

	var outcome map[string]any
	tool := Tool{
		Name:                 appName,
		applicationID:        objectids.ApplicationID(appID),
		applicationVersionID: objectids.ApplicationVersionID(*snap.VersionID),
	}
	if h.pipelineRunHook != nil {
		outcome = h.pipelineRunHook(ctx, schema, projectID, actorID, tool, task)
	} else {
		outcome = h.runAgentToolWithObserver(ctx, schema, projectID, actorID, tool, task, nil)
	}

	if outcome["isError"] == true {
		msg := ToolExecutionUnavailableReason
		if content, ok := outcome["content"].([]map[string]any); ok && len(content) > 0 {
			if text, _ := content[0]["text"].(string); text != "" {
				msg = truncateUTF8(text, maxRunPipelineOutputRunes)
			}
		}
		return jsonExecution(http.StatusUnprocessableEntity, map[string]any{
			"status":         "error",
			"application_id": appID.String(),
			"version_id":     snap.VersionID.String(),
			"message":        msg,
		})
	}
	var outputText string
	if content, ok := outcome["content"].([]map[string]any); ok && len(content) > 0 {
		outputText, _ = content[0]["text"].(string)
	}
	truncated := len([]rune(outputText)) > maxRunPipelineOutputRunes
	if truncated {
		outputText = truncateUTF8(outputText, maxRunPipelineOutputRunes)
	}
	resp := map[string]any{
		"status":         "completed",
		"application_id": appID.String(),
		"version_id":     snap.VersionID.String(),
		"output":         outputText,
	}
	if truncated {
		resp["truncated"] = true
	}
	return jsonExecution(http.StatusOK, resp)
}

func draftStoreErrorExecution(err error) (internalApplicationExecution, error) {
	switch {
	case errors.Is(err, ErrDraftNotFound):
		return jsonExecution(http.StatusNotFound, map[string]any{"error": "pipeline draft session not found or expired"})
	case errors.Is(err, ErrDraftRevisionConflict):
		return jsonExecution(http.StatusConflict, map[string]any{
			"status":  "conflict",
			"message": "Draft revision mismatch; re-check current revision and retry.",
		})
	case errors.Is(err, ErrDraftRevisionLimit):
		return jsonExecution(http.StatusConflict, map[string]any{
			"status":  "revision_limit",
			"message": "Draft reached maximum revision limit; start a new draft session.",
		})
	case errors.Is(err, ErrDraftTooLarge):
		return jsonExecution(http.StatusBadRequest, map[string]any{
			"status":  "invalid",
			"message": err.Error(),
		})
	default:
		return internalApplicationExecution{}, err
	}
}
