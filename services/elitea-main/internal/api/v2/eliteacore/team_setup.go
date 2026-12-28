package eliteacore

// The setup step of a team import (issue 4113): what the archive says the
// team needs, what the person chooses, and what the server checks.
//
// Three rules hold for every line of it.
//
//  1. An archive never approves anything. The `team.setup` block of an
//     archive is read as suggestions that prefill the step. Only the
//     top-level `setup` of the request, which a person or a script sends,
//     carries a choice, and only `setup.approve_delegations` approves.
//  2. The delegation edges are derived from the members, never read from the
//     archive, so an archive can neither hide an edge nor invent one.
//  3. Every choice is checked on the server again: the credential, the model,
//     the tier and the right to approve do not depend on what the browser
//     showed.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	appgrants "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/delegationgrants"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

// The refusal codes of the setup step, beside the team import's own.
const (
	teamSetupInvalid   = "team_setup_invalid"
	teamSetupForbidden = "delegation_approval_forbidden"
)

// teamSetupApprovePermission is the right that approves a delegation grant on
// the Tools row of an agent: the right to edit it.
const teamSetupApprovePermission = "models.applications.application.update"

// ImportDelegations is the delegation grant use case as the team import needs
// it (application/delegationgrants.Service).
type ImportDelegations interface {
	ApprovalMode(ctx context.Context, projectID objectids.ProjectID) (governed, secondApprover bool)
	Propose(ctx context.Context, req appgrants.ProposeRequest) (appgrants.View, error)
	Approve(ctx context.Context, projectID objectids.ProjectID, callerID objectids.ApplicationID, grantID objectids.ObjectID, approver objectids.UserID, choose []dg.Item) (appgrants.View, error)
	List(ctx context.Context, projectID objectids.ProjectID, callerID objectids.ApplicationID, history bool) ([]appgrants.View, error)
}

// ImportTierSetter raises the tier of an agent the import created.
type ImportTierSetter interface {
	RaiseNewAgentTierTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, applicationID objectids.ApplicationID, actor objectids.UserID, tier agentlifecycle.Tier) error
}

// WithImportDelegations composes the delegation grants of the team import's
// setup step. Without it the import proposes no grant of its own and the
// grants the sync writes after a save stay pending.
func WithImportDelegations(delegations ImportDelegations) Option {
	return func(handler *Handler) { handler.importDelegations = delegations }
}

// WithImportTierSetter composes the write of the tier a team import chose.
// Without it a choice of a tier above low is refused.
func WithImportTierSetter(setter ImportTierSetter) Option {
	return func(handler *Handler) { handler.importTierSetter = setter }
}

// WithImportToolkitSettings composes what binds a credential to an imported
// toolkit: the schema source that names the credential fields of a toolkit
// type, and the resolver that proves the person may use the credential and
// that it has the right type. Without the resolver a credential choice is
// refused: it cannot be checked.
func WithImportToolkitSettings(definitions toolkits.ToolkitSettingsDefinitionSource, validator toolkits.ToolkitSettingsValidator) Option {
	return func(handler *Handler) {
		handler.importToolkitDefs = definitions
		handler.importSettingsValidator = validator
	}
}

// teamDeclared is the `team.setup` block of an archive: suggestions.
type teamDeclared struct {
	Agents []struct {
		ImportUUID      string `json:"import_uuid"`
		RiskTier        string `json:"risk_tier"`
		ModelCapability string `json:"model_capability"`
	} `json:"agents"`
	Toolkits []struct {
		ImportUUID     string `json:"import_uuid"`
		CredentialType string `json:"credential_type"`
		AlwaysDraft    *bool  `json:"always_draft"`
	} `json:"toolkits"`
}

// The model capabilities an archive may ask for, as the catalogue states them.
var teamModelCapabilities = map[string]bool{"reasoning": true, "vision": true, "low_tier": true, "high_tier": true}

// teamSetupChoices is the `setup` of the request: the person's choices.
type teamSetupChoices struct {
	ApproveDelegations bool `json:"approve_delegations"`
	Agents             []struct {
		ImportUUID string `json:"import_uuid"`
		RiskTier   string `json:"risk_tier"`
		Model      *struct {
			Name      string `json:"name"`
			ProjectID string `json:"project_id"`
		} `json:"model"`
	} `json:"agents"`
	Toolkits []teamToolkitChoice `json:"toolkits"`
}

type teamToolkitChoice struct {
	ImportUUID  string `json:"import_uuid"`
	Credentials []struct {
		Field       string `json:"field"`
		EliteaTitle string `json:"elitea_title"`
		Private     bool   `json:"private"`
	} `json:"credentials"`
	AlwaysDraft *bool `json:"always_draft"`
}

// setupRefusal is a refused choice. status is 422, or 403 for an approval
// the person has no right to give.
type setupRefusal struct {
	status  int
	code    string
	message string
	field   string
}

func (r *setupRefusal) write(w http.ResponseWriter) {
	extra := map[string]any{}
	if r.field != "" {
		extra["field"] = r.field
	}
	writeTeamImportRefusal(w, r.status, r.code, r.message, extra)
}

func invalidSetup(field, format string, args ...any) *setupRefusal {
	return &setupRefusal{status: http.StatusUnprocessableEntity, code: teamSetupInvalid, field: field, message: fmt.Sprintf(format, args...)}
}

// setupToolkit is one toolkit entry of the document.
type setupToolkit struct {
	uuid, name, kind string
	settings         map[string]any
}

// setupDoc is the document as the setup step reads it.
type setupDoc struct {
	agents     map[string]map[string]any
	agentOrder []string
	toolkits   map[string]setupToolkit
	// entries are the toolkit entries themselves, by import_uuid, so a choice
	// that lives in an entry (always-draft) is written where the import reads.
	entries map[string]map[string]any
}

func newSetupDoc(entities []any, agents map[string]map[string]any, roster []string) setupDoc {
	doc := setupDoc{agents: agents, agentOrder: roster, toolkits: map[string]setupToolkit{}, entries: map[string]map[string]any{}}
	for _, raw := range entities {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if entity, _ := entry["entity"].(string); entity != "toolkits" {
			continue
		}
		uuid, _ := entry["import_uuid"].(string)
		if uuid == "" {
			continue
		}
		name, _ := entry["name"].(string)
		kind, _ := entry["type"].(string)
		if kind == "" {
			kind = "custom"
		}
		settings, _ := entry["settings"].(map[string]any)
		doc.toolkits[uuid] = setupToolkit{uuid: uuid, name: name, kind: kind, settings: settings}
		doc.entries[uuid] = entry
	}
	return doc
}

// toolUse is one toolkit an agent's first version links, with the tools of
// the link.
type toolUse struct {
	toolkit  setupToolkit
	selected []string
}

// agentToolUses lists the toolkits of the first version of an agent, which is
// the version the team pins and the grants are written from.
func (d setupDoc) agentToolUses(uuid string) []toolUse {
	versions, _ := d.agents[uuid]["versions"].([]any)
	if len(versions) == 0 {
		return nil
	}
	version, _ := versions[0].(map[string]any)
	tools, _ := version["tools"].([]any)
	var uses []toolUse
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		ref, _ := tool["import_uuid"].(string)
		toolkit, found := d.toolkits[ref]
		if !found {
			continue
		}
		uses = append(uses, toolUse{toolkit: toolkit, selected: effectiveToolNames(tool["selected_tools"], toolkit.settings)})
	}
	return uses
}

// setupEdge is one delegation of the team: the caller holds a sub-agent
// toolkit that points at the callee, and the callee holds toolkits.
type setupEdge struct {
	caller, callee string
	uses           []toolUse
}

// setupEdges derives the delegations from the members: an `application`
// toolkit of one agent of the document that names another. A callee that
// holds no toolkit needs no grant and is left out.
func (d setupDoc) setupEdges() []setupEdge {
	var edges []setupEdge
	for _, caller := range d.agentOrder {
		seen := map[string]bool{}
		for _, use := range d.agentToolUses(caller) {
			if use.toolkit.kind != "application" {
				continue
			}
			callee, _ := use.toolkit.settings["import_uuid"].(string)
			if _, inDocument := d.agents[callee]; !inDocument || callee == caller || seen[callee] {
				continue
			}
			seen[callee] = true
			var held []toolUse
			for _, calleeUse := range d.agentToolUses(callee) {
				if calleeUse.toolkit.kind != "application" {
					held = append(held, calleeUse)
				}
			}
			if len(held) > 0 {
				edges = append(edges, setupEdge{caller: caller, callee: callee, uses: held})
			}
		}
	}
	return edges
}

func agentName(entry map[string]any) string {
	name, _ := entry["name"].(string)
	return strings.TrimSpace(name)
}

// declaredSetup reads the archive's suggestions. A block that cannot be read
// is no suggestion: it is never an error, because it changes nothing.
func declaredSetup(body teamImportBody) teamDeclared {
	var declared teamDeclared
	if len(body.Setup) > 0 {
		_ = json.Unmarshal(body.Setup, &declared)
	}
	return declared
}

// parseTeamSetup reads the person's choices and checks that each names an
// entry of the document. A request without `setup` is the empty choice.
func parseTeamSetup(bodyMap map[string]any, doc setupDoc) (teamSetupChoices, *setupRefusal) {
	var setup teamSetupChoices
	raw, present := bodyMap["setup"]
	if !present || raw == nil {
		return setup, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return setup, invalidSetup("setup", "the setup could not be read")
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&setup); err != nil {
		return setup, invalidSetup("setup", "the setup is not valid: %s", err.Error())
	}
	seen := map[string]bool{}
	for index, choice := range setup.Agents {
		field := fmt.Sprintf("setup.agents[%d]", index)
		if _, found := doc.agents[choice.ImportUUID]; !found {
			return setup, invalidSetup(field, "the setup names an agent the file does not carry")
		}
		if seen["a:"+choice.ImportUUID] {
			return setup, invalidSetup(field, "the setup names an agent twice")
		}
		seen["a:"+choice.ImportUUID] = true
		if choice.RiskTier != "" && !agentlifecycle.Tier(choice.RiskTier).Valid() {
			return setup, invalidSetup(field+".risk_tier", "the risk tier is low, medium, high or critical")
		}
		if choice.Model != nil {
			if _, ok := objectids.Param[objectids.ProjectID](choice.Model.ProjectID); !ok || strings.TrimSpace(choice.Model.Name) == "" {
				return setup, invalidSetup(field+".model", "a model needs a name and the id of its project")
			}
		}
	}
	for index, choice := range setup.Toolkits {
		field := fmt.Sprintf("setup.toolkits[%d]", index)
		toolkit, found := doc.toolkits[choice.ImportUUID]
		if !found || toolkit.kind == "application" {
			return setup, invalidSetup(field, "the setup names a toolkit the file does not carry")
		}
		if seen["t:"+choice.ImportUUID] {
			return setup, invalidSetup(field, "the setup names a toolkit twice")
		}
		seen["t:"+choice.ImportUUID] = true
		if choice.AlwaysDraft != nil && toolkit.kind != "github" {
			return setup, invalidSetup(field+".always_draft", "only a GitHub toolkit has this setting")
		}
	}
	return setup, nil
}

// newToolkitIDs is the id of each toolkit row an import wrote, by import_uuid.
// A toolkit the person chose to reuse is not in it.
func newToolkitIDs(all map[string]objectids.ToolkitID, reused map[objectids.ToolkitID]bool) map[string]objectids.ToolkitID {
	out := make(map[string]objectids.ToolkitID, len(all))
	for uuid, id := range all {
		if !reused[id] {
			out[uuid] = id
		}
	}
	return out
}

// withReused puts the settings and the type of an existing toolkit, which the
// person chose to use, in place of the file's own for that entry. The grant
// covers the toolkit that exists, so the step and the settling of the grants
// must read it: the person approves what they see.
func (d setupDoc) withReused(entities []any, reuse map[int]toolkitReuse) setupDoc {
	for index, chosen := range reuse {
		entry, _ := entities[index].(map[string]any)
		uuid, _ := entry["import_uuid"].(string)
		toolkit, found := d.toolkits[uuid]
		if !found {
			continue
		}
		toolkit.kind = chosen.toolkitType
		toolkit.settings = chosen.settings
		if toolkit.settings == nil {
			toolkit.settings = map[string]any{}
		}
		d.toolkits[uuid] = toolkit
	}
	return d
}
