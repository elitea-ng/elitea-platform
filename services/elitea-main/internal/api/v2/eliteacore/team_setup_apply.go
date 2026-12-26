package eliteacore

// The choices of the setup step, checked before the transaction opens and
// written inside it. A refused choice keeps nothing of the team.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerruncaps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
)

// githubAlwaysDraftKey is the GitHub toolkit setting that makes every pull
// request the toolkit opens a draft (#3870).
const githubAlwaysDraftKey = "always_draft_pull_requests"

func remarshal(from any, into any) error {
	encoded, err := json.Marshal(from)
	if err != nil {
		return err
	}
	return json.Unmarshal(encoded, into)
}

// credentialBinding is one credential the person chose for a field of a
// toolkit, already checked.
type credentialBinding struct {
	field   string
	title   string
	private bool
}

// preparedSetup is the setup after the checks that run before the
// transaction: what the transaction writes.
type preparedSetup struct {
	tiers       map[string]agentlifecycle.Tier // by agent import_uuid, above low only
	credentials map[string][]credentialBinding // by toolkit import_uuid
}

// prepareTeamSetup checks the choices against the document and the project,
// and puts the choices that live in the entries (the model of an agent, the
// always-draft setting of a toolkit) into them, so the import writes them with
// the entries. It reads the project and writes nothing.
func (h *Handler) prepareTeamSetup(ctx context.Context, project objectids.ProjectID, doc setupDoc, setup teamSetupChoices) (preparedSetup, *setupRefusal, error) {
	prepared := preparedSetup{tiers: map[string]agentlifecycle.Tier{}, credentials: map[string][]credentialBinding{}}
	for _, toolkit := range doc.toolkits {
		if _, err := setupTargets(toolkit); err != nil {
			return prepared, invalidSetup("toolkits."+toolkit.uuid, "the allowed targets of the toolkit %q are not valid", toolkit.name), nil
		}
	}
	for index, choice := range setup.Toolkits {
		field := fmt.Sprintf("setup.toolkits[%d]", index)
		toolkit := doc.toolkits[choice.ImportUUID]
		if choice.AlwaysDraft != nil {
			entry := doc.entries[choice.ImportUUID]
			settings, _ := entry["settings"].(map[string]any)
			if settings == nil {
				settings = map[string]any{}
			}
			settings[githubAlwaysDraftKey] = *choice.AlwaysDraft
			entry["settings"] = settings
		}
		bindings, refusal, err := h.checkCredentialChoices(ctx, project, toolkit, field, choice)
		if refusal != nil || err != nil {
			return prepared, refusal, err
		}
		if len(bindings) > 0 {
			prepared.credentials[choice.ImportUUID] = bindings
		}
	}
	models := importModelResolver{}
	for _, choice := range setup.Agents {
		if choice.Model != nil && !models.ready {
			models = h.importModelResolverFor(ctx, project.String())
		}
	}
	for index, choice := range setup.Agents {
		field := fmt.Sprintf("setup.agents[%d]", index)
		if choice.Model != nil {
			if agentTypeOf(doc.agents[choice.ImportUUID]) == "pipeline" {
				return prepared, invalidSetup(field+".model", "a pipeline has no model of its own"), nil
			}
			if refusal := pinChosenModel(models, doc.agents[choice.ImportUUID], field, choice.Model.Name, choice.Model.ProjectID); refusal != nil {
				return prepared, refusal, nil
			}
		}
		if tier := agentlifecycle.Tier(choice.RiskTier); choice.RiskTier != "" && tier != agentlifecycle.TierLow {
			if h.importTierSetter == nil {
				return prepared, invalidSetup(field+".risk_tier", "the risk tier cannot be set here"), nil
			}
			prepared.tiers[choice.ImportUUID] = tier
		}
	}
	refusal, err := h.checkRunCapsAtTiers(ctx, doc, prepared.tiers)
	return prepared, refusal, err
}

// pinChosenModel puts the chosen model into every version of an agent. The
// model must be one the project's catalogue holds under exactly that name and
// project: a name the catalogue lacks would fall back to the default model.
func pinChosenModel(models importModelResolver, entry map[string]any, field, name, projectText string) *setupRefusal {
	project, _ := objectids.Param[objectids.ProjectID](projectText)
	if !models.ready {
		return invalidSetup(field+".model", "the model catalogue cannot be read, so the model cannot be checked")
	}
	found := false
	for index := range models.catalog.Items {
		item := &models.catalog.Items[index]
		if item.Name == name && item.ProjectID == project {
			found = true
		}
	}
	if !found {
		return invalidSetup(field+".model", "the model is not in the catalogue of this project")
	}
	versions, _ := entry["versions"].([]any)
	for _, raw := range versions {
		version, _ := raw.(map[string]any)
		if kind, _ := version["agent_type"].(string); kind == "pipeline" {
			continue
		}
		settings, _ := version["llm_settings"].(map[string]any)
		if settings == nil {
			settings = map[string]any{}
		}
		settings["model_name"] = name
		settings["model_project_id"] = project.String()
		version["llm_settings"] = settings
	}
	return nil
}

// checkRunCapsAtTiers checks the run caps of every version of every agent
// against the platform's cap for the tier the agent will have: the chosen
// one, else low. The import's own check, which assumes low, is deferred when
// the setup chose a tier (the caller sets deferRunCapTier).
func (h *Handler) checkRunCapsAtTiers(ctx context.Context, doc setupDoc, tiers map[string]agentlifecycle.Tier) (*setupRefusal, error) {
	if h.runCaps == nil || len(tiers) == 0 {
		return nil, nil
	}
	for _, uuid := range doc.agentOrder {
		tier := agentlifecycle.TierLow
		if chosen, ok := tiers[uuid]; ok {
			tier = chosen
		}
		versions, _ := doc.agents[uuid]["versions"].([]any)
		for index, raw := range versions {
			version, _ := raw.(map[string]any)
			meta, _ := version["meta"].(map[string]any)
			err := h.runCaps.CheckAtTier(ctx, tier, meta)
			var refusal *workerruncaps.CapRaiseError
			switch {
			case err == nil:
			case errors.As(err, &refusal):
				return invalidSetup(fmt.Sprintf("agents.%s.versions[%d].meta.run_caps.%s", uuid, index, refusal.Cap),
					"the run cap %s of %q is %g, above the %s tier's cap of %g", refusal.Cap, agentName(doc.agents[uuid]),
					refusal.Requested, refusal.Tier, refusal.TierCap), nil
			default:
				return nil, err
			}
		}
	}
	return nil, nil
}

// checkCredentialChoices proves, for each credential the person chose for a
// toolkit, that the field is a credential field of the toolkit's type and
// that the person may use the credential and it has the type the field
// accepts: the resolver the toolkit save uses answers both. The answer says
// which field failed and never why a credential is invisible.
func (h *Handler) checkCredentialChoices(ctx context.Context, project objectids.ProjectID, toolkit setupToolkit, field string, choice teamToolkitChoice) ([]credentialBinding, *setupRefusal, error) {
	if len(choice.Credentials) == 0 {
		return nil, nil, nil
	}
	fields := map[string]bool{}
	for _, known := range h.credentialFieldsOf(toolkit.kind) {
		fields[known.Field] = true
	}
	principal, _ := auth.UserFromContext(ctx)
	userID, userOK := principal.OwningUserID()
	var bindings []credentialBinding
	for index, credential := range choice.Credentials {
		where := fmt.Sprintf("%s.credentials[%d]", field, index)
		title := strings.TrimSpace(credential.EliteaTitle)
		if !fields[credential.Field] || title == "" {
			return nil, invalidSetup(where, "%q is not a credential field of this toolkit", credential.Field), nil
		}
		if h.importSettingsValidator == nil || !userOK {
			return nil, invalidSetup(where, "the credential cannot be checked, so it cannot be set here"), nil
		}
		settings := map[string]any{}
		for key, value := range toolkit.settings {
			settings[key] = value
		}
		settings[credential.Field] = map[string]any{"elitea_title": title, "private": credential.Private}
		_, err := h.importSettingsValidator.Resolve(ctx, configurationapp.CurrentToolkitSettingsRequest{
			ToolkitType: toolkit.kind, Settings: settings, ProjectID: project, UserID: userID,
			Mode: configurationapp.CurrentToolkitSettingsReferenceMode, RefuseCredentialReference: true,
		})
		var validation *configurationapp.CurrentToolkitSettingsValidationError
		switch {
		case err == nil:
		case errors.As(err, &validation):
			for _, violation := range validation.Violations {
				if violation.Field == credential.Field || strings.HasPrefix(violation.Field, credential.Field+".") {
					return nil, invalidSetup(where, "the credential %q cannot be used for this toolkit: choose another one", title), nil
				}
			}
		default:
			return nil, nil, err
		}
		bindings = append(bindings, credentialBinding{field: credential.Field, title: title, private: credential.Private})
	}
	return bindings, nil, nil
}

// writeTeamSetup writes the choices that need a row: the tier of each agent
// and the credential of each toolkit, in the import's transaction.
func (h *Handler) writeTeamSetup(ctx context.Context, tx pgx.Tx, schema string, project objectids.ProjectID, actor objectids.UserID, outcome importOutcome, prepared preparedSetup) error {
	for uuid, tier := range prepared.tiers {
		written, found := outcome.agents[uuid]
		if !found {
			return fmt.Errorf("the agent %s was not written", uuid)
		}
		if err := h.importTierSetter.RaiseNewAgentTierTx(ctx, tx, project, written.appID, actor, tier); err != nil {
			return err
		}
	}
	for uuid, bindings := range prepared.credentials {
		id, found := outcome.toolkits[uuid]
		if !found {
			continue // an existing toolkit the person chose to use: its credential stays as it is
		}
		patch := map[string]any{}
		for _, binding := range bindings {
			patch[binding.field] = map[string]any{"elitea_title": binding.title, "private": binding.private}
		}
		encoded, err := json.Marshal(patch)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.elitea_tools SET settings = COALESCE(settings, '{}'::jsonb) || $2::jsonb WHERE id = $1`, schema), id, encoded); err != nil {
			return fmt.Errorf("bind the credential of toolkit %s: %w", uuid, err)
		}
	}
	return nil
}

// chosenTier reports whether the setup raises any agent above the tier of a
// new agent.
func chosenTier(setup teamSetupChoices) bool {
	for _, choice := range setup.Agents {
		if choice.RiskTier != "" && agentlifecycle.Tier(choice.RiskTier) != agentlifecycle.TierLow {
			return true
		}
	}
	return false
}
