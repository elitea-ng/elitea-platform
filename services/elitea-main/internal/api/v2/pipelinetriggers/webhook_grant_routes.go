package pipelinetriggers

// The routes of the grant of "run without asking" for a webhook (ADR-0069
// decision 14, issue 4587).
//
// A grant lets the runs of ONE webhook use a short list of write or send tools
// without a person to approve each call. It is the grant of ADR-0045 for a run
// nobody started in person, and it is given only by the owner of the webhook,
// for one released version, one signed secret, a named list of tools and a
// date. Everything below is checked here, on the server; the screen only shows
// the same rules. The same rules are checked again before every run
// (webhook_grant_admit.go) and again by the start of the run
// (agentexecution/unattended_webhook.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/webhookgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitnaming"
)

// The codes of the grant routes.
var (
	codeGrantForbidden  = wireCode(faults.WebhookGrantForbidden)
	codeGrantProjectOff = wireCode(faults.WebhookGrantProjectOff)
	codeGrantExists     = wireCode(faults.WebhookGrantExists)
	codeGrantNotFound   = wireCode(faults.WebhookGrantNotFound)
	codeGrantRefused    = wireCode(faults.WebhookGrantRefused)
	codeGrantInvalid    = wireCode(faults.WebhookGrantInvalid)
)

// The reasons of 422 webhook_grant_refused. Each says what to change.
const (
	grantRefusedNotAnAgent         = "not_an_agent"
	grantRefusedUnsignedMode       = "unsigned_mode"
	grantRefusedBaseVersion        = "base_version"
	grantRefusedNotActive          = "webhook_not_active"
	grantRefusedToolNotResolved    = "tool_not_resolved"
	grantRefusedCategory           = "category_not_allowed"
	grantRefusedCategoryWithheld   = "category_withheld"
	grantRefusedTier               = "tier_not_allowed"
	grantRefusedTierHITL           = "tier_requires_hitl"
	grantRefusedConditional        = "conditional_candidate"
	grantRefusedGuardrail          = "guardrail_sensitive"
	grantRefusedTargetListNeeded   = "target_list_required"
	grantRefusedTargetsMismatch    = "targets_differ"
	grantRefusedAnyTarget          = "any_target_not_confirmed"
	grantRefusedAnyTargetGoverned  = "any_target_not_allowed_governed"
	grantRefusedPrivateData        = "private_data_not_confirmed"
	grantRefusedChanged            = "no_longer_holds"
	grantRefusedNestedAgent        = "nested_agent"
	grantRefusedMandate            = "mandate_required"
	maxGrantBodyTargetsPerToolList = toolkittargets.MaxTargets
)

// grantToolView is one named tool as the routes show it.
type grantToolView struct {
	ToolkitName string   `json:"toolkit_name"`
	ToolName    string   `json:"tool_name"`
	Category    string   `json:"category"`
	Targets     []string `json:"targets"`
}

// grantView is one grant as the routes show it.
type grantView struct {
	ID             string                         `json:"id"`
	WebhookID      string                         `json:"webhook_id"`
	VersionID      objectids.ApplicationVersionID `json:"version_id"`
	OwnerID        objectids.UserID               `json:"owner_id"`
	Tools          []grantToolView                `json:"tools"`
	State          string                         `json:"state"`
	LapseReason    string                         `json:"lapse_reason,omitempty"`
	ExpiresAt      time.Time                      `json:"expires_at"`
	MaxRunsPerHour int                            `json:"max_runs_per_hour"`
	MaxUsesPerDay  int                            `json:"max_uses_per_day"`
	MaxSpendPerDay float64                        `json:"max_spend_per_day"`
	Confirmations  map[string]any                 `json:"confirmations"`
	CreatedAt      time.Time                      `json:"created_at"`
	RenewedAt      *time.Time                     `json:"renewed_at,omitempty"`
	EndedAt        *time.Time                     `json:"ended_at,omitempty"`
}

func grantViewOf(grant repos.WebhookGrant) grantView {
	tools := make([]grantToolView, 0, len(grant.Tools))
	for _, tool := range grant.Tools {
		targets := tool.Targets
		if targets == nil {
			targets = []string{}
		}
		tools = append(tools, grantToolView{
			ToolkitName: tool.ToolkitName, ToolName: tool.ToolName, Category: tool.Category, Targets: targets,
		})
	}
	confirmations := grant.Confirmations
	if confirmations == nil {
		confirmations = map[string]any{}
	}
	return grantView{
		ID: grant.ID.String(), WebhookID: grant.WebhookID.String(), VersionID: grant.VersionID, OwnerID: grant.OwnerID,
		Tools: tools, State: grant.State, LapseReason: grant.LapseReason, ExpiresAt: grant.ExpiresAt,
		MaxRunsPerHour: grant.MaxRunsPerHour, MaxUsesPerDay: grant.MaxUsesPerDay, MaxSpendPerDay: grant.MaxSpendPerDay,
		Confirmations: confirmations, CreatedAt: grant.CreatedAt, RenewedAt: grant.RenewedAt, EndedAt: grant.EndedAt,
	}
}

// grantNoLongerHolds answers 422 webhook_grant_refused with the reason
// no_longer_holds and, in lapse_reason, what changed, so a screen can say it.
func grantNoLongerHolds(w http.ResponseWriter, lapseReason string) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
		"error":        "the grant no longer holds (" + lapseReason + "); make a new one",
		"code":         codeGrantRefused,
		"reason":       grantRefusedChanged,
		"lapse_reason": lapseReason,
	})
}

// grantRefusal answers 422 webhook_grant_refused with the reason and, when it
// names one, the tool.
func grantRefusal(w http.ResponseWriter, reason, tool, message string) {
	body := map[string]any{"error": message, "code": codeGrantRefused, "reason": reason}
	if tool != "" {
		body["tool"] = tool
	}
	writeJSON(w, http.StatusUnprocessableEntity, body)
}

// failGrantWrite answers a refusal of the grant store. It reports whether it
// answered.
func (h *Handler) failGrantWrite(w http.ResponseWriter, err error, what string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, repos.ErrWebhookGrantsForbidden):
		writeCodedError(w, http.StatusConflict, codeGrantForbidden,
			"this platform does not allow a webhook to run tools without asking")
	case errors.Is(err, repos.ErrWebhookGrantsProjectOff):
		writeCodedError(w, http.StatusConflict, codeGrantProjectOff,
			"this project does not allow a webhook to run tools without asking")
	case errors.Is(err, repos.ErrWebhookGrantActive):
		writeCodedError(w, http.StatusConflict, codeGrantExists,
			"this webhook already has a grant; withdraw it first")
	case errors.Is(err, repos.ErrWebhookGrantNotFound):
		writeCodedError(w, http.StatusNotFound, codeGrantNotFound, "this webhook has no active grant")
	case errors.Is(err, repos.ErrWebhookGrantInvalid):
		writeCodedError(w, http.StatusBadRequest, codeGrantInvalid, err.Error())
	default:
		h.log().Error("pipelinetriggers: "+what, "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
	}
	return true
}

// grantToolkit is a toolkit of a version, as a grant names it.
type grantToolkit struct {
	ID       string
	Name     string
	Type     string
	Selected []string
	Pins     map[string]string
	Settings map[string]any
}

// versionGrantToolkits reads the toolkits of a version the way the frozen run
// names them: the runtime name, the selected tools, the pinned categories.
func (h *Handler) versionGrantToolkits(
	ctx context.Context, schema string, versionID objectids.ApplicationVersionID,
) ([]grantToolkit, error) {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
SELECT tool.id::text, tool.type, COALESCE(tool.name, ''), COALESCE(tool.settings::text, '{}'), COALESCE(mapping.selected_tools::text, 'null')
  FROM %[1]s.entity_tool_mapping AS mapping
  JOIN %[1]s.elitea_tools AS tool ON tool.id = mapping.tool_id
 WHERE mapping.entity_version_id = $1 AND tool.type <> 'application'
 ORDER BY tool.created_at, tool.id`, schema), versionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []grantToolkit
	for rows.Next() {
		var id, toolType, name, settingsText, selectedText string
		if err := rows.Scan(&id, &toolType, &name, &settingsText, &selectedText); err != nil {
			return nil, err
		}
		toolkit := grantToolkit{ID: id, Name: toolkitnaming.RuntimeName(name, toolType), Type: toolType, Pins: map[string]string{}}
		if json.Unmarshal([]byte(settingsText), &toolkit.Settings) != nil || toolkit.Settings == nil {
			toolkit.Settings = map[string]any{}
		}
		if pins, ok := toolkit.Settings["pinned_tools"].([]any); ok {
			for _, pin := range pins {
				if entry, ok := pin.(map[string]any); ok {
					pinName, _ := entry["name"].(string)
					pinCategory, _ := entry["category"].(string)
					toolkit.Pins[pinName] = pinCategory
				}
			}
		}
		_ = json.Unmarshal([]byte(selectedText), &toolkit.Selected) // 'null' and a non-list read as every tool
		out = append(out, toolkit)
	}
	return out, rows.Err()
}

// versionIsAmbiguous reports a version whose grant could reach a tool nobody
// named: it attaches another agent as a tool (the worker matches a granted tool
// by toolkit name in the tools of any agent it calls), or two of its toolkits
// have the same runtime name.
func (h *Handler) versionIsAmbiguous(ctx context.Context, schema string, versionID objectids.ApplicationVersionID) (bool, error) {
	var nested bool
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT EXISTS (
    SELECT 1 FROM %[1]s.entity_tool_mapping AS mapping
      JOIN %[1]s.elitea_tools AS tool ON tool.id = mapping.tool_id
     WHERE mapping.entity_version_id = $1 AND tool.type = 'application')`, schema), versionID).Scan(&nested); err != nil {
		return false, err
	}
	if nested {
		return true, nil
	}
	toolkits, err := h.versionGrantToolkits(ctx, schema, versionID)
	if err != nil {
		return false, err
	}
	names := map[string]bool{}
	for _, toolkit := range toolkits {
		if names[toolkit.Name] {
			return true, nil
		}
		names[toolkit.Name] = true
	}
	return false, nil
}

// resolve finds the toolkit and the category of a named tool. A toolkit with a
// selected list holds only those tools; one with none holds them all.
func resolveGrantTool(toolkits []grantToolkit, toolkitName, toolName string) (grantToolkit, toolcategory.Category, bool) {
	for _, toolkit := range toolkits {
		if toolkit.Name != toolkitName {
			continue
		}
		if len(toolkit.Selected) > 0 {
			found := false
			for _, selected := range toolkit.Selected {
				found = found || selected == toolName
			}
			if !found {
				return grantToolkit{}, "", false
			}
		}
		if pinned, ok := toolkit.Pins[toolName]; ok {
			if category, parsed := toolcategory.Parse(pinned); parsed {
				return toolkit, category, true
			}
			return toolkit, toolcategory.Default, true
		}
		return toolkit, toolcategory.Of(toolkit.Type, toolName), true
	}
	return grantToolkit{}, "", false
}

// createGrantBody is what a create reads.
type createGrantBody struct {
	Tools []struct {
		ToolkitName string   `json:"toolkit_name"`
		ToolName    string   `json:"tool_name"`
		Targets     []string `json:"targets"`
	} `json:"tools"`
	ExpiresAt                  *time.Time `json:"expires_at"`
	ConfirmPrivateDataCanLeave bool       `json:"confirm_private_data_can_leave"`
	ConfirmAnyTarget           bool       `json:"confirm_any_target"`
	MaxRunsPerHour             int        `json:"max_runs_per_hour"`
	MaxUsesPerDay              int        `json:"max_uses_per_day"`
	// MaxSpendPerDay is the most the grant may spend in a day, in US dollars.
	// Absent, it is the platform maximum (defaultGrantSpend); it may be lower,
	// never higher.
	MaxSpendPerDay *float64 `json:"max_spend_per_day"`
	// Secret is the new secret of a webhook whose secret the sender makes (a
	// GitLab signing token). Empty for every other webhook.
	Secret string `json:"secret"`
}

// grantPlan is a grant that passed every rule, before the secret is replaced.
type grantPlan struct {
	tools         []repos.WebhookGrantTool
	digest        string
	confirmations map[string]any
	// mandateEnds is the end of the mandate of the webhook under governed
	// credentials (zero otherwise). A grant never outlasts it.
	mandateEnds time.Time
}

// CreateWebhookGrant makes the grant of a webhook. The owner only. It replaces
// the secret at once, with no overlap: a body that was signed under the old
// secret cannot be sent again under the grant. The new secret is in the answer,
// shown once.
func (h *Handler) CreateWebhookGrant(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	actorID, ok := h.ownerWriter(w, r, route, hook)
	if !ok {
		return
	}
	if h.grantStore == nil || h.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "the credential store is not available on this deployment")
		return
	}
	raw, err := readSettingsBody(r)
	var body createGrantBody
	if err != nil || len(raw) == 0 || json.Unmarshal(raw, &body) != nil {
		writeError(w, http.StatusBadRequest, "the body must be a JSON object with `tools`")
		return
	}
	plan, ok := h.planGrant(w, r, route, hook, actorID, body)
	if !ok {
		return
	}
	settings, err := h.grantStore.PlatformSettings(r.Context())
	if err != nil {
		h.log().Error("pipelinetriggers: read the webhook grant settings", "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		return
	}
	expires := time.Now().Add(time.Duration(settings.DefaultDays) * 24 * time.Hour)
	if body.ExpiresAt != nil {
		expires = *body.ExpiresAt
	}
	if !plan.mandateEnds.IsZero() && expires.After(plan.mandateEnds) {
		expires = plan.mandateEnds // rule 11: never later than the mandate
	}
	// Every rule that can be read is decided BEFORE the secret is touched, so a
	// refusal leaves the old secret as it was.
	spend, err := grantSpendLimit(body.MaxSpendPerDay, h.defaultGrantSpend(r.Context(), route.projectID, hook.ApplicationID, settings))
	if h.failGrantWrite(w, err, "check the spend limit of a grant") {
		return
	}
	draft := repos.NewWebhookGrant{
		ProjectID: route.projectID, WebhookID: hook.ID, VersionID: hook.VersionID, OwnerID: hook.OwnerID,
		CreatedBy: actorID, Tools: plan.tools, ToolSetDigest: plan.digest, Confirmations: plan.confirmations,
		ExpiresAt: expires, MaxRunsPerHour: body.MaxRunsPerHour, MaxUsesPerDay: body.MaxUsesPerDay, MaxSpendPerDay: spend,
	}
	if h.failGrantWrite(w, h.grantStore.CheckNew(r.Context(), draft), "check the grant of a webhook") {
		return
	}
	change := secretChange{Supplied: body.Secret}
	change, ok = h.checkSuppliedSecret(w, hook, change)
	if !ok {
		return
	}
	// The secret and the grant are ONE write. The row of the grant records which
	// secret it was made under (a later change of the secret ends it). The
	// grant is inserted in the transaction that replaces the secret; when the
	// insert is refused (a race with the switch or with another maker) the
	// transaction rolls back and the old secret is put back in the vault.
	var grant repos.WebhookGrant
	change.InSameWrite = func(ctx context.Context, tx pgx.Tx, updated webhookRow) error {
		if updated.RotatedAt == nil {
			return errors.New("the secret has no time of change")
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s.inbound_webhooks SET keys_for_secret_life = true WHERE id = $1::uuid`, route.schema), hook.ID.String()); err != nil {
			return fmt.Errorf("keep the delivery keys of a webhook with a grant: %w", err)
		}
		made := draft
		made.SecretRotatedAt = *updated.RotatedAt
		var createErr error
		grant, createErr = h.grantStore.CreateTx(ctx, tx, made)
		return createErr
	}
	updated, secret, stale, err := h.writeSecret(r.Context(), route.schema, hook.ID, change)
	switch {
	case errors.Is(err, errRotationInProgress):
		writeCodedError(w, http.StatusConflict, codeRotationInProgress,
			"a rotation of the secret of this webhook is still running; regenerate the secret to end it at once")
		return
	case errors.Is(err, errSecretUnreadable):
		writeCodedError(w, http.StatusConflict, codeSecretUnreadable, "the stored secret of this webhook could not be read; regenerate the secret")
		return
	case errors.Is(err, repos.ErrWebhookGrantsForbidden), errors.Is(err, repos.ErrWebhookGrantsProjectOff),
		errors.Is(err, repos.ErrWebhookGrantActive), errors.Is(err, repos.ErrWebhookGrantInvalid):
		h.failGrantWrite(w, err, "make the grant of a webhook")
		return
	case h.failWebhookWrite(w, err, "replace the secret for a grant"):
		return
	}
	h.deleteWebhookSecrets(r.Context(), stale)
	h.annotateWebhook(r, webhookActionGrantCreated, updated, route.projectID)
	view := withWebhookSecret(h.webhookViewOf(r.Context(), updated, time.Now()), secret)
	writeJSON(w, http.StatusCreated, map[string]any{"grant": grantViewOf(grant), "webhook": view})
}

// planGrant checks everything a grant needs before the secret is touched. It
// answers the refusal itself.
func (h *Handler) planGrant(
	w http.ResponseWriter, r *http.Request, route webhookRoute, hook webhookRow, actorID objectids.UserID,
	body createGrantBody,
) (grantPlan, bool) {
	ctx := r.Context()
	switch {
	case hook.State != webhookStateActive:
		grantRefusal(w, grantRefusedNotActive, "", "only an active webhook can have a grant")
		return grantPlan{}, false
	case hook.TargetKind == TargetKindWorkspaceThread:
		grantRefusal(w, grantRefusedNotAnAgent, "", "only the webhook of an agent can have a grant")
		return grantPlan{}, false
	case !webhookgrant.SignedMode(hook.AuthMode):
		grantRefusal(w, grantRefusedUnsignedMode, "",
			"a grant needs a webhook that signs each request; a secret that is only sent as a bearer is not enough")
		return grantPlan{}, false
	}
	target, err := h.resolveRunTarget(ctx, route.schema, hook.VersionID, pipelinesAndAgents)
	if err != nil {
		h.log().Error("pipelinetriggers: read the target of a webhook for a grant", "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		return grantPlan{}, false
	}
	if target.IsPipeline {
		grantRefusal(w, grantRefusedNotAnAgent, "", "only the webhook of an agent can have a grant")
		return grantPlan{}, false
	}
	var versionName string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT name FROM %s.application_versions WHERE id = $1`, route.schema), hook.VersionID).Scan(&versionName); err != nil {
		h.log().Error("pipelinetriggers: read the version of a webhook for a grant", "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		return grantPlan{}, false
	}
	if versionName == "base" {
		grantRefusal(w, grantRefusedBaseVersion, "", "a grant is made for a released version, not for the draft")
		return grantPlan{}, false
	}
	platform, err := h.grantStore.PlatformSettings(ctx)
	if err != nil {
		h.log().Error("pipelinetriggers: read the webhook grant settings", "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		return grantPlan{}, false
	}
	if !platform.Allowed {
		h.failGrantWrite(w, repos.ErrWebhookGrantsForbidden, "")
		return grantPlan{}, false
	}
	if on, err := h.grantStore.ProjectSwitch(ctx, route.projectID); err != nil || !on {
		if err != nil {
			h.log().Error("pipelinetriggers: read the project switch of the webhook grants", "err", err)
			writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		} else {
			h.failGrantWrite(w, repos.ErrWebhookGrantsProjectOff, "")
		}
		return grantPlan{}, false
	}
	if _, err := h.grantStore.Active(ctx, route.projectID, hook.ID); err == nil {
		h.failGrantWrite(w, repos.ErrWebhookGrantActive, "")
		return grantPlan{}, false
	}
	if len(body.Tools) == 0 || len(body.Tools) > platformconfigMaxTools {
		writeCodedError(w, http.StatusBadRequest, codeGrantInvalid, fmt.Sprintf("name from 1 to %d tools", platformconfigMaxTools))
		return grantPlan{}, false
	}
	if !body.ConfirmPrivateDataCanLeave {
		grantRefusal(w, grantRefusedPrivateData, "",
			"confirm that the data the agent can read may leave through these tools")
		return grantPlan{}, false
	}
	if h.connectionsRefused(w, r, route.projectID, hook.VersionID, hook.OwnerID) {
		return grantPlan{}, false
	}
	plan := grantPlan{}
	if h.governed != nil {
		active, ends, err := h.mandateStanding(ctx, hook)
		if err != nil {
			h.log().Error("pipelinetriggers: read the mandate of a webhook for a grant", "err", err)
			writeError(w, http.StatusInternalServerError, "the grant could not be saved")
			return grantPlan{}, false
		}
		if !active {
			grantRefusal(w, grantRefusedMandate, "", "under credential governance a grant needs a webhook with an active mandate")
			return grantPlan{}, false
		}
		plan.mandateEnds = ends
	}
	rules, err := h.grantRules(ctx)
	if err != nil {
		h.log().Error("pipelinetriggers: read the rules of the platform for a grant", "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		return grantPlan{}, false
	}
	tier, err := h.agentTier(ctx, route.projectID, hook.ApplicationID)
	if err != nil {
		h.log().Error("pipelinetriggers: read the tier of an agent for a grant", "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		return grantPlan{}, false
	}
	// The tools the administrators marked as sensitive are a guardrail. When
	// they cannot be read the grant is not made: a tool that may be one would
	// run without asking.
	guardrails, err := platformconfig.LoadGuardrails(ctx, h.pool)
	if err != nil {
		h.log().Error("pipelinetriggers: read the sensitive tools for a grant", "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		return grantPlan{}, false
	}
	toolkits, err := h.versionGrantToolkits(ctx, route.schema, hook.VersionID)
	if err != nil {
		h.log().Error("pipelinetriggers: read the toolkits of a version for a grant", "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		return grantPlan{}, false
	}
	if nested, err := h.versionIsAmbiguous(ctx, route.schema, hook.VersionID); err != nil {
		h.log().Error("pipelinetriggers: read the nested agents of a version for a grant", "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		return grantPlan{}, false
	} else if nested {
		grantRefusal(w, grantRefusedNestedAgent, "",
			"an agent that calls another agent, or has two toolkits with one name, cannot have a grant")
		return grantPlan{}, false
	}
	plan.confirmations = map[string]any{
		"private_data_can_leave": true, "confirmed_by": actorID.String(), "confirmed_at": time.Now().UTC().Format(time.RFC3339),
	}
	anyTarget := false
	seen := map[string]bool{}
	for _, named := range body.Tools {
		name := named.ToolkitName + "/" + named.ToolName
		toolkit, category, found := resolveGrantTool(toolkits, named.ToolkitName, named.ToolName)
		if !found || webhookgrant.Wildcard(named.ToolkitName) || webhookgrant.Wildcard(named.ToolName) {
			grantRefusal(w, grantRefusedToolNotResolved, name, "this tool is not one the agent version can call")
			return grantPlan{}, false
		}
		if seen[name] {
			writeCodedError(w, http.StatusBadRequest, codeGrantInvalid, "a tool is named twice")
			return grantPlan{}, false
		}
		seen[name] = true
		_, sensitive := guardrails.SensitiveMatch(named.ToolName, toolkit.Type, toolkit.Name)
		if reason, text := judgeGrantTool(rules, tier, category, sensitive); reason != "" {
			grantRefusal(w, reason, name, text)
			return grantPlan{}, false
		}
		targets, reason, text := h.grantTargets(toolkit, named.Targets)
		if reason != "" {
			grantRefusal(w, reason, name, text)
			return grantPlan{}, false
		}
		anyTarget = anyTarget || len(targets) == 0
		plan.tools = append(plan.tools, repos.WebhookGrantTool{
			ToolkitName: named.ToolkitName, ToolkitID: toolkit.ID, ToolName: named.ToolName,
			Category: string(category), Targets: targets,
		})
	}
	if anyTarget {
		switch {
		case h.governed != nil:
			grantRefusal(w, grantRefusedAnyTargetGoverned, "",
				"a tool with no list of allowed targets cannot run without asking under credential governance")
			return grantPlan{}, false
		case !body.ConfirmAnyTarget:
			grantRefusal(w, grantRefusedAnyTarget, "",
				"a tool with no list of allowed targets can reach every target its credential reaches; confirm it")
			return grantPlan{}, false
		}
		plan.confirmations["any_target"] = true
	}
	digest, err := h.versionToolDigest(ctx, route.projectID, hook.ApplicationID, hook.VersionID)
	if err != nil {
		h.log().Error("pipelinetriggers: read the tool set of a version for a grant", "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		return grantPlan{}, false
	}
	plan.digest = digest
	return plan, true
}

// platformconfigMaxTools is the most tools a grant names.
const platformconfigMaxTools = 16

// judgeGrantTool applies the rules of the platform to one tool. It returns the
// reason and a sentence, or "".
func judgeGrantTool(rules webhookgrant.Rules, tier agentlifecycle.Tier, category toolcategory.Category, sensitive bool) (string, string) {
	switch rules.JudgeTool(tier, category, sensitive) {
	case webhookgrant.CategoryNotAllowed:
		return grantRefusedCategory, "only a tool that writes or sends can run without asking; a delete, a payment and a code run always ask"
	case webhookgrant.TierNotAllowed:
		return grantRefusedTier, "an agent at the critical tier always asks"
	case webhookgrant.CategoryWithheld:
		return grantRefusedCategoryWithheld, "an administrator keeps this kind of tool from running without asking"
	case webhookgrant.TierRequiresHITL:
		return grantRefusedTierHITL, "the approval policy requires a person to approve this kind of tool at the tier of this agent"
	case webhookgrant.ConditionalCandidate:
		return grantRefusedConditional, "this tool asks after the agent reads content from outside, so a grant cannot cover it"
	case webhookgrant.GuardrailSensitive:
		return grantRefusedGuardrail, "an administrator marked this tool as sensitive, and a grant lifts only the approval of the approval policy, never a guardrail"
	}
	return "", ""
}

// grantTargets reads the confirmed targets of a tool. A toolkit family with a
// target list needs the list, and the owner must confirm exactly that list; a
// family with none has no targets to confirm, and the caller asks the owner to
// confirm "any target".
func (h *Handler) grantTargets(toolkit grantToolkit, confirmed []string) ([]string, string, string) {
	if !toolkittargets.HasTargets(toolkit.Type) {
		if len(confirmed) != 0 {
			return nil, grantRefusedTargetsMismatch, "this toolkit has no list of allowed targets to confirm"
		}
		return nil, "", ""
	}
	listed, err := toolkittargets.Parse(toolkit.Type, toolkit.Settings)
	if err != nil || len(listed) == 0 {
		return nil, grantRefusedTargetListNeeded,
			"this toolkit has no list of allowed targets; set the list on the toolkit first"
	}
	got := append([]string(nil), confirmed...)
	sort.Strings(got)
	if len(got) > maxGrantBodyTargetsPerToolList || strings.Join(got, "\x00") != strings.Join(listed, "\x00") {
		return nil, grantRefusedTargetsMismatch, "confirm exactly the targets that the toolkit lists"
	}
	return listed, "", ""
}

// GetWebhookGrant reads the newest grant of a webhook in any state, so a screen
// can say how the last one ended. The owner and a holder of ManagePermission.
func (h *Handler) GetWebhookGrant(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	if _, ok := h.seesWebhook(w, r, route, hook); !ok {
		return
	}
	if h.grantStore == nil {
		h.failGrantWrite(w, repos.ErrWebhookGrantNotFound, "")
		return
	}
	grant, err := h.grantStore.Latest(r.Context(), route.projectID, hook.ID)
	if h.failGrantWrite(w, err, "read the grant of a webhook") {
		return
	}
	writeJSON(w, http.StatusOK, grantViewOf(grant))
}

// RenewWebhookGrant moves the end of the active grant. It widens nothing, and
// it is refused (and the grant lapses) if anything the grant was made for has
// changed. The owner only.
func (h *Handler) RenewWebhookGrant(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	if _, ok := h.ownerWriter(w, r, route, hook); !ok {
		return
	}
	// No body renews for the default period.
	raw, err := readSettingsBody(r)
	var body struct {
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if err != nil || (len(strings.TrimSpace(string(raw))) > 0 && json.Unmarshal(raw, &body) != nil) {
		writeError(w, http.StatusBadRequest, "the body must be a JSON object")
		return
	}
	stored, err := h.grantStore.Active(r.Context(), route.projectID, hook.ID)
	if h.failGrantWrite(w, err, "read the grant of a webhook") {
		return
	}
	if reason, differs := h.grantLapseReason(r.Context(), route.schema, route.projectID, hook.ID, stored); differs {
		h.voidGrant(r.Context(), route.projectID, hook.ID, reason)
		grantNoLongerHolds(w, reason)
		return
	} else if reason != "" {
		writeError(w, http.StatusServiceUnavailable, "the grant could not be checked")
		return
	}
	settings, err := h.grantStore.PlatformSettings(r.Context())
	if err != nil {
		h.log().Error("pipelinetriggers: read the webhook grant settings", "err", err)
		writeError(w, http.StatusInternalServerError, "the grant could not be saved")
		return
	}
	expires := time.Now().Add(time.Duration(settings.DefaultDays) * 24 * time.Hour)
	if body.ExpiresAt != nil {
		expires = *body.ExpiresAt
	}
	if _, ends, err := h.mandateStanding(r.Context(), hook); err == nil && !ends.IsZero() && expires.After(ends) {
		expires = ends // rule 11: never later than the mandate
	}
	grant, err := h.grantStore.Renew(r.Context(), route.projectID, hook.ID, expires)
	if h.failGrantWrite(w, err, "renew the grant of a webhook") {
		return
	}
	h.annotateWebhook(r, webhookActionGrantRenewed, hook, route.projectID)
	writeJSON(w, http.StatusOK, grantViewOf(grant))
}

// WithdrawWebhookGrant ends the grant at the request of a person. The owner, or
// a holder of ManagePermission. The runs of the webhook ask again from the next
// call; a run that is already going is stopped (webhook_grant_stop.go).
func (h *Handler) WithdrawWebhookGrant(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	caller, ok := h.seesWebhook(w, r, route, hook)
	if !ok {
		return
	}
	if !caller.isOwner(hook) && !caller.Manages {
		writeCodedError(w, http.StatusForbidden, codeNotOwner, "only the owner of a webhook, or an administrator, may withdraw its grant")
		return
	}
	grant, err := h.grantStore.Withdraw(r.Context(), route.projectID, hook.ID, caller.ID)
	if h.failGrantWrite(w, err, "withdraw the grant of a webhook") {
		return
	}
	h.stopGrantRuns(r.Context(), route.projectID, []string{grant.ID.String()})
	if caller.ID != grant.OwnerID {
		h.notifyGrantEnded(r.Context(), route.projectID, grant) // an administrator ended it: the owner is told
	}
	h.annotateWebhook(r, webhookActionGrantWithdrawn, hook, route.projectID)
	writeJSON(w, http.StatusOK, grantViewOf(grant))
}

// grantSettingsView is the switches of the grants as a project administrator
// reads them.
type grantSettingsView struct {
	// PlatformAllowed is the platform switch (approvals.webhook_grants).
	PlatformAllowed bool `json:"platform_allowed"`
	// ProjectEnabled is the switch of this project.
	ProjectEnabled bool `json:"project_enabled"`
	// MaxDays is the longest a grant may last.
	MaxDays int `json:"max_days"`
	// MaxRunsPerHour and MaxUsesPerDay are the highest limits a grant may have.
	MaxRunsPerHour int `json:"max_runs_per_hour"`
	MaxUsesPerDay  int `json:"max_uses_per_day"`
}

// managerOnly reads the caller and answers 403 unless they hold
// ManagePermission.
func (h *Handler) managerOnly(w http.ResponseWriter, r *http.Request, route webhookRoute) (webhookCaller, bool) {
	caller, ok := h.callerOf(w, r, route)
	if !ok {
		return webhookCaller{}, false
	}
	if !caller.Manages {
		writeCodedError(w, http.StatusForbidden, codeManageRequired, "only a project administrator may do this to a webhook")
		return webhookCaller{}, false
	}
	return caller, true
}

// GetWebhookGrantSettings reads the switches. ManagePermission only.
func (h *Handler) GetWebhookGrantSettings(w http.ResponseWriter, r *http.Request) {
	route, ok := h.routeProject(w, r)
	if !ok {
		return
	}
	if _, ok := h.managerOnly(w, r, route); !ok {
		return
	}
	h.writeGrantSettings(w, r, route.projectID)
}

func (h *Handler) writeGrantSettings(w http.ResponseWriter, r *http.Request, projectID objectids.ProjectID) {
	platform, err := h.grantStore.PlatformSettings(r.Context())
	if err != nil {
		h.log().Error("pipelinetriggers: read the webhook grant settings", "err", err)
		writeError(w, http.StatusInternalServerError, "the settings could not be read")
		return
	}
	on, err := h.grantStore.ProjectSwitch(r.Context(), projectID)
	if err != nil {
		h.log().Error("pipelinetriggers: read the project switch of the webhook grants", "err", err)
		writeError(w, http.StatusInternalServerError, "the settings could not be read")
		return
	}
	writeJSON(w, http.StatusOK, grantSettingsView{
		PlatformAllowed: platform.Allowed, ProjectEnabled: on, MaxDays: platform.MaxDays,
		MaxRunsPerHour: platform.MaxRunsPerHour, MaxUsesPerDay: platform.MaxUsesPerDay,
	})
}

// PutWebhookGrantSettings saves the switch of the project. Turning it off ends
// every active grant of the project at once, and stops their runs. Turning it
// on needs the platform switch to allow it. ManagePermission only.
func (h *Handler) PutWebhookGrantSettings(w http.ResponseWriter, r *http.Request) {
	route, ok := h.routeProject(w, r)
	if !ok {
		return
	}
	caller, ok := h.managerOnly(w, r, route)
	if !ok {
		return
	}
	raw, err := readSettingsBody(r)
	var body struct {
		ProjectEnabled *bool `json:"project_enabled"`
	}
	if err != nil || json.Unmarshal(raw, &body) != nil || body.ProjectEnabled == nil {
		writeError(w, http.StatusBadRequest, "`project_enabled` is required")
		return
	}
	if *body.ProjectEnabled {
		platform, err := h.grantStore.PlatformSettings(r.Context())
		if err != nil {
			h.log().Error("pipelinetriggers: read the webhook grant settings", "err", err)
			writeError(w, http.StatusInternalServerError, "the settings could not be saved")
			return
		}
		if !platform.Allowed {
			h.failGrantWrite(w, repos.ErrWebhookGrantsForbidden, "")
			return
		}
	}
	h.recordGrantSwitch(r.Context(), route.projectID, *body.ProjectEnabled, caller.ID)
	if err := h.SetWebhookGrantSwitch(r.Context(), route.projectID, *body.ProjectEnabled, caller.ID); err != nil {
		h.log().Error("pipelinetriggers: save the project switch of the webhook grants", "err", err)
		writeError(w, http.StatusInternalServerError, "the settings could not be saved")
		return
	}
	h.writeGrantSettings(w, r, route.projectID)
}

// WithdrawAllWebhookGrants ends every active grant of the project at once and
// stops their runs. ManagePermission only. It is the one button for "stop
// everything that runs without asking".
func (h *Handler) WithdrawAllWebhookGrants(w http.ResponseWriter, r *http.Request) {
	route, ok := h.routeProject(w, r)
	if !ok {
		return
	}
	caller, ok := h.managerOnly(w, r, route)
	if !ok {
		return
	}
	ended, err := h.grantStore.WithdrawProject(r.Context(), route.projectID, caller.ID)
	if err != nil {
		h.log().Error("pipelinetriggers: withdraw the grants of a project", "err", err)
		writeError(w, http.StatusInternalServerError, "the grants could not be withdrawn")
		return
	}
	ids := make([]string, 0, len(ended))
	for _, item := range ended {
		h.recordGrantEvent(r.Context(), webhookActionGrantWithdrawn, item.ProjectID, item.Grant)
		if item.Grant.OwnerID != caller.ID {
			h.notifyGrantEnded(r.Context(), item.ProjectID, item.Grant)
		}
		ids = append(ids, item.Grant.ID.String())
	}
	h.stopGrantRuns(r.Context(), route.projectID, ids)
	writeJSON(w, http.StatusOK, map[string]any{"withdrawn": len(ended)})
}

// grantSpendLimit is the spend limit per day a new grant gets. platformMax is
// the most the platform allows for this agent (0 when it sets no cap). With no
// request the grant takes the maximum. A request may be lower; a request above
// the maximum, below zero or not a number is refused, and so is "no limit" (0)
// when the platform has a cap, so the owner cannot lift a cap by asking for 0.
func grantSpendLimit(requested *float64, platformMax float64) (float64, error) {
	if requested == nil {
		return platformMax, nil
	}
	value := *requested
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", repos.ErrWebhookGrantInvalid, fmt.Sprintf(format, args...))
	}
	switch {
	case math.IsNaN(value) || math.IsInf(value, 0) || value < 0:
		return 0, invalid("the spend limit per day must be a number that is not below 0")
	case platformMax > 0 && (value == 0 || value > platformMax):
		return 0, invalid("the spend limit per day must be above 0 and at most %.2f dollars", platformMax)
	}
	return value, nil
}

// defaultGrantSpend is the spend limit per day of a new grant: the per-run cap
// of the tier of the agent times the platform multiplier. 0 (no limit) when the
// tier has no per-run cap, or when the caps cannot be read: the per-run caps of
// the run itself still apply.
func (h *Handler) defaultGrantSpend(
	ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID,
	settings platformconfig.WebhookGrantSettings,
) float64 {
	tier, err := h.agentTier(ctx, projectID, applicationID)
	if err != nil {
		return 0
	}
	caps, err := platformconfig.LoadRunCaps(ctx, h.pool)
	if err != nil {
		return 0
	}
	return settings.SpendPerDay(caps.For(tier).MaxSpend)
}
