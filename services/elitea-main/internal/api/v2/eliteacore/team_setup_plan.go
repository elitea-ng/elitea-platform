package eliteacore

// The read behind the confirmation step of a team import: what the document
// needs set up, derived on the server. Nothing is written.

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// credentialField is one field of a toolkit's settings that names a saved
// credential, and the credential types it accepts.
type credentialField struct {
	Field string   `json:"field"`
	Types []string `json:"types"`
}

// credentialFieldsOf names the credential fields of a toolkit type, from the
// same definitions the toolkit form reads. Only fields whose types belong to
// the `credentials` section are listed: a vector-store field is no credential
// of the toolkit. A type the source does not know has none.
func (h *Handler) credentialFieldsOf(toolkitType string) []credentialField {
	if h.importToolkitDefs == nil || toolkitType == "" {
		return []credentialField{}
	}
	definitions, properties, found, err := h.importToolkitDefs.ToolkitSettingsDefinitions(toolkitType)
	if err != nil || !found {
		return []credentialField{}
	}
	fields := []credentialField{}
	for name, raw := range properties {
		property, _ := raw.(map[string]any)
		accepted, _ := property["configuration_types"].([]any)
		var types []string
		for _, item := range accepted {
			kind, _ := item.(string)
			definition, _ := definitions[kind].(map[string]any)
			metadata, _ := definition["metadata"].(map[string]any)
			if section, _ := metadata["section"].(string); kind != "" && section == "credentials" {
				types = append(types, kind)
			}
		}
		if len(types) > 0 {
			sort.Strings(types)
			fields = append(fields, credentialField{Field: name, Types: types})
		}
	}
	sort.Slice(fields, func(i, j int) bool { return fields[i].Field < fields[j].Field })
	return fields
}

// setupTargets reads the allowed-targets list of a toolkit entry. An entry the
// parser refuses is a refusal of the document, not a quiet empty list.
func setupTargets(toolkit setupToolkit) ([]string, error) {
	if !toolkittargets.HasTargets(toolkit.kind) {
		return nil, nil
	}
	list, err := toolkittargets.Parse(toolkit.kind, toolkit.settings)
	if err != nil {
		return nil, err
	}
	if toolkittargets.DefaultOutside(toolkit.kind, toolkit.settings, list) {
		return nil, toolkittargets.ErrInvalid
	}
	return list, nil
}

// planDelegationToolkit is one toolkit of a delegation as the step lists it.
func (h *Handler) planDelegationToolkit(use toolUse, governed bool) (map[string]any, *setupRefusal) {
	targets, err := setupTargets(use.toolkit)
	if err != nil {
		return nil, invalidSetup("toolkits."+use.toolkit.uuid, "the allowed targets of the toolkit %q are not valid", use.toolkit.name)
	}
	if targets == nil {
		targets = []string{}
	}
	tools := make([]map[string]any, 0, len(use.selected))
	for _, name := range use.selected {
		access := "write"
		if toolcategory.Of(use.toolkit.kind, name) == toolcategory.Read {
			access = "read"
		}
		tools = append(tools, map[string]any{"name": name, "access": access})
	}
	return map[string]any{
		"import_uuid": use.toolkit.uuid, "name": use.toolkit.name, "type": use.toolkit.kind,
		"all_tools": len(use.selected) == 0, "tools": tools, "allowed_targets": targets,
		// A toolkit that has targets and an empty list reaches whatever its
		// credential reaches. The governed profile asks for a list first
		// (ADR-0044 amendment 2, A2.3).
		"target_list_required": governed && toolkittargets.HasTargets(use.toolkit.kind) && len(targets) == 0,
	}, nil
}

// TeamImportSetupPlan is POST /elitea_core/team_import_setup/prompt_lib/{projectID}.
func (h *Handler) TeamImportSetupPlan(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID := chi.URLParam(r, "projectID")
	schema, ok := tenantSchema(w, projectID)
	if !ok {
		return
	}
	project, projectOK := objectids.Param[objectids.ProjectID](projectID)
	if !projectOK {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "project not found"})
		return
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, maxTeamImportBody+1))
	if err != nil || len(bodyBytes) > maxTeamImportBody {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unable to read the request body"})
		return
	}
	entities, bodyMap, refusal := importEntitiesFrom(bodyBytes)
	if refusal == "" && bodyMap == nil {
		refusal = "the request body must be an object with a team and an applications array"
	}
	if refusal != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": refusal})
		return
	}
	body, bodyRefusal := teamBodyOf(bodyMap)
	if bodyRefusal != "" {
		writeTeamImportRefusal(w, http.StatusUnprocessableEntity, teamImportInvalid, bodyRefusal, nil)
		return
	}
	agents := agentEntriesByUUID(entities)
	if _, _, text := teamFromBody(body, agents); text != "" {
		writeTeamImportRefusal(w, http.StatusUnprocessableEntity, teamImportInvalid, text, nil)
		return
	}
	if missing := missingToolkitReferences(entities, agents); len(missing) > 0 {
		writeTeamImportRefusal(w, http.StatusUnprocessableEntity, teamImportMissingTools,
			"Some agents use toolkits or sub-agents the file does not carry: "+strings.Join(missing, "; ")+".",
			map[string]any{"missing": missing})
		return
	}
	// A toolkit the person chose to use is read as it exists: the grant covers
	// that toolkit, so the tools and targets shown are its own.
	reuse, reuseRefusal, err := h.toolkitReuseChoices(ctx, projectID, schema, entities)
	if err != nil {
		slog.ErrorContext(ctx, "team import setup: the toolkit choices could not be checked", "schema", schema, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": importWriteFailed})
		return
	}
	if reuseRefusal != nil {
		writeTeamImportRefusal(w, http.StatusConflict, reuseRefusal.code, reuseRefusal.message,
			map[string]any{"import_uuid": reuseRefusal.importUUID, "toolkit_id": reuseRefusal.toolkitID})
		return
	}
	doc := newSetupDoc(entities, agents, body.Members).withReused(entities, reuse)
	plan, planRefusal := h.buildSetupPlan(ctx, project, doc, declaredSetup(body))
	if planRefusal != nil {
		planRefusal.write(w)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

// teamBodyOf reads the `team` object of a team import body.
func teamBodyOf(bodyMap map[string]any) (teamImportBody, string) {
	var body teamImportBody
	raw, present := bodyMap["team"]
	if !present || raw == nil {
		return body, "the request body must carry a team object"
	}
	if err := remarshal(raw, &body); err != nil {
		return body, "the request body must carry a team object"
	}
	return body, ""
}

func (h *Handler) buildSetupPlan(ctx context.Context, project objectids.ProjectID, doc setupDoc, declared teamDeclared) (map[string]any, *setupRefusal) {
	governed, secondApprover := false, false
	if h.importDelegations != nil {
		governed, secondApprover = h.importDelegations.ApprovalMode(ctx, project)
	}
	approval := map[string]any{"mode": "approve"}
	switch {
	case !h.callerHolds(ctx, project.String(), teamSetupApprovePermission):
		approval = map[string]any{"mode": "none", "reason": "no_right"}
	case governed:
		approval = map[string]any{"mode": "request"}
	case secondApprover:
		approval = map[string]any{"mode": "none", "reason": "second_approver_required"}
	}

	delegations := []map[string]any{}
	for _, edge := range doc.setupEdges() {
		toolkitsOut := []map[string]any{}
		for _, use := range edge.uses {
			item, refusal := h.planDelegationToolkit(use, governed)
			if refusal != nil {
				return nil, refusal
			}
			toolkitsOut = append(toolkitsOut, item)
		}
		delegations = append(delegations, map[string]any{
			"caller_import_uuid": edge.caller, "callee_import_uuid": edge.callee,
			"caller_name": agentName(doc.agents[edge.caller]), "callee_name": agentName(doc.agents[edge.callee]),
			"toolkits": toolkitsOut,
		})
	}

	declaredToolkits := map[string]bool{}
	for _, item := range declared.Toolkits {
		if item.AlwaysDraft != nil {
			declaredToolkits[item.ImportUUID] = *item.AlwaysDraft
		}
	}
	toolkitsOut := []map[string]any{}
	uuids := make([]string, 0, len(doc.toolkits))
	for uuid, toolkit := range doc.toolkits {
		if toolkit.kind != "application" {
			uuids = append(uuids, uuid)
		}
	}
	sort.Strings(uuids)
	for _, uuid := range uuids {
		toolkit := doc.toolkits[uuid]
		item := map[string]any{
			"import_uuid": uuid, "name": toolkit.name, "type": toolkit.kind,
			"credential_fields": h.credentialFieldsOf(toolkit.kind), "supports_always_draft": toolkit.kind == "github",
		}
		if toolkit.kind == "github" {
			// The value the step shows. The file's own setting and the
			// author's suggestion may differ: the safer one, on, is the default.
			own, _ := toolkit.settings[githubAlwaysDraftKey].(bool)
			item["always_draft"] = own || declaredToolkits[uuid]
		}
		toolkitsOut = append(toolkitsOut, item)
	}

	models := h.importModelResolverFor(ctx, project.String())
	agentsOut := []map[string]any{}
	for _, uuid := range doc.agentOrder {
		item := map[string]any{"import_uuid": uuid, "name": agentName(doc.agents[uuid]), "models": []map[string]any{}}
		if agentTypeOf(doc.agents[uuid]) != "pipeline" { // a pipeline has no model of its own
			item["models"] = planModels(models, declaredCapability(declared, uuid))
		}
		for _, suggestion := range declared.Agents {
			if suggestion.ImportUUID != uuid {
				continue
			}
			if agentlifecycle.Tier(suggestion.RiskTier).Valid() {
				item["risk_tier"] = suggestion.RiskTier
			}
			if teamModelCapabilities[suggestion.ModelCapability] {
				item["model_capability"] = suggestion.ModelCapability
			}
		}
		if calls := ownToolCalls(doc.agents[uuid]); calls > 0 {
			item["run_caps_tool_calls"] = calls
		}
		agentsOut = append(agentsOut, item)
	}

	tiers := []map[string]any{}
	if h.runCaps != nil {
		caps, err := h.runCaps.CapsByTier(ctx)
		if err != nil {
			slog.ErrorContext(ctx, "team import setup: the platform run caps could not be read", "error", err)
			return nil, &setupRefusal{status: http.StatusInternalServerError, code: teamImportFailed, message: importWriteFailed}
		}
		for _, tier := range []agentlifecycle.Tier{agentlifecycle.TierLow, agentlifecycle.TierMedium, agentlifecycle.TierHigh, agentlifecycle.TierCritical} {
			tiers = append(tiers, map[string]any{"tier": string(tier), "caps": runCapsJSON(caps[tier])})
		}
	}
	return map[string]any{
		"approval": approval, "delegations": delegations, "toolkits": toolkitsOut, "agents": agentsOut, "tiers": tiers,
	}, nil
}

func runCapsJSON(caps platformconfig.TierRunCaps) map[string]any {
	return map[string]any{
		"max_tool_calls": caps.MaxToolCalls, "max_model_turns": caps.MaxModelTurns,
		"max_records_read": caps.MaxRecordsRead, "max_spend": caps.MaxSpend,
	}
}

func declaredCapability(declared teamDeclared, uuid string) string {
	for _, suggestion := range declared.Agents {
		if suggestion.ImportUUID == uuid && teamModelCapabilities[suggestion.ModelCapability] {
			return suggestion.ModelCapability
		}
	}
	return ""
}

// planModels lists the project's catalogue, the models with the suggested
// capability first.
func planModels(models importModelResolver, capability string) []map[string]any {
	out := []map[string]any{}
	if !models.ready {
		return out
	}
	defaultItem := models.defaultItem()
	for index := range models.catalog.Items {
		item := &models.catalog.Items[index]
		entry := map[string]any{
			"name": item.Name, "project_id": item.ProjectID, "matches": modelHasCapability(item.SupportsReasoning, item.SupportsVision, item.LowTier, item.HighTier, capability),
		}
		if item.DisplayName != nil {
			entry["display_name"] = *item.DisplayName
		}
		if defaultItem != nil && item.Name == defaultItem.Name && item.ProjectID == defaultItem.ProjectID {
			entry["default"] = true
		}
		out = append(out, entry)
	}
	sort.SliceStable(out, func(i, j int) bool {
		left, _ := out[i]["matches"].(bool)
		right, _ := out[j]["matches"].(bool)
		return left && !right
	})
	return out
}

func modelHasCapability(reasoning, vision, low, high *bool, capability string) bool {
	flag := map[string]*bool{"reasoning": reasoning, "vision": vision, "low_tier": low, "high_tier": high}[capability]
	return flag != nil && *flag
}

// ownToolCalls is the tool-call cap an agent's first version asks for in its
// own run caps, 0 when it sets none.
func ownToolCalls(entry map[string]any) int64 {
	versions, _ := entry["versions"].([]any)
	if len(versions) == 0 {
		return 0
	}
	version, _ := versions[0].(map[string]any)
	meta, _ := version["meta"].(map[string]any)
	caps, _ := meta["run_caps"].(map[string]any)
	switch calls := caps["max_tool_calls"].(type) {
	case float64:
		return int64(calls)
	case int64:
		return calls
	}
	return 0
}
