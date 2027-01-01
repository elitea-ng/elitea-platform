package admin

// The admin Configuration page's read/write surface — unit A14, issue #200.
//
//	GET  /console/plugin_config_values/console/{section}  — current values
//	PUT  /console/plugin_config_values/console/{section}  — save them
//	GET  /console/plugin_config_values/prompt_lib/resources      — the one public section
//
// ## What the legacy page configured, and why almost none of it survives
//
// The reference Configuration page is not a form over a settings table. The
// legacy runtime has no settings table. Every runtime announces its loaded
// plugins every 15 seconds over the Arbiter bus — name, parsed config, raw
// config YAML and an `admin_schema.json` — and the admin plugin keeps the last
// announcement of each in an IN-PROCESS dict with a 60-second freshness cut-off
// (legacy/plugins/bootstrap/tools/event.py:29-103,
// legacy/plugins/admin/events/runtime_remote.py:28-50). The GET aggregates that
// dict. The PUT re-serialises the whole of a plugin's YAML with the changed
// paths patched in and fires `bootstrap_runtime_update` fire-and-forget; a
// handler on the target runtime upserts the bytes into THAT runtime's own
// `plugin_config` table and calls `descriptor.load_config()`
// (legacy/plugins/admin/api/v2/plugin_config_values.py:275-305,
// core/providers/internal/db_config.py:65-88 in the legacy runtime's own package).
//
// That is legacy plugin loading over Arbiter transport, which AGENTS.md's
// architecture boundaries name explicitly as things the target architecture does
// NOT preserve. There is no dict of announcements here, no plugin descriptor to
// reconfigure, and no plan for either.
//
// So the sections divide, and the division is declared BY THE SERVER
// (`unavailableReason` in config_schemas.go) rather than decided in the page:
//
//   - `resources` — the Help Center cards every user sees. Owned here, in
//     `centry.platform_config`, and READ BACK by the Help Center: the public
//     `prompt_lib` route below is the same one the legacy runtime exposes for
//     exactly this section (`_PUBLIC_SECTIONS = {"resources"}`), and
//     apps/elitea-web's `pages/help-center` now calls it. This is the whole of
//     the page's live write surface, and it is live end to end.
//   - everything else — legacy plugin configuration with no store and no
//     consumer in this platform. Those sections answer 501 WITH A REASON on
//     both verbs, and the page renders the reason instead of a form. A form
//     over values nothing reads is the worst version of this defect: the
//     operator believes the setting took effect.
//
// The three shapes this replaced were all present at once: `PluginConfigValues`
// returned the schema's DEFAULTS as if they were current values (a read that
// answers a different question — it reports what the platform would do if
// nothing were configured, which is indistinguishable from a fresh install);
// `PluginConfigValuesSave` was `writeJSON(200, {"values":{},"requires_restart":[]})`
// with the request body never read at all; and `ResourcesConfig` — the route the
// Help Center is meant to call — returned chat and upload limits
// (`max_file_size`, `max_context_length`, …) under no `values` wrapper, so even
// a client that called it got nothing it could use. Issue #26 records the
// symptom: every Help Center card renders "No links configured".
//
// ## The security boundary of this page
//
// A configuration surface is where a client gets to choose values the SERVER
// later acts on, so two families are refused rather than accepted-and-ignored:
//
//  1. **Link URLs.** A resource card's links are rendered as anchors to every
//     authenticated user on the platform. An unchecked URL there is stored XSS
//     via `javascript:`, and a stored `data:` document is the same thing with
//     extra steps. `validateLinks` accepts http and https only. This is the one
//     writable section, so it is the one place a hostile value could actually
//     land.
//  2. **Credentials.** Several fields in the (unavailable) `auth` section are
//     `format: password` — an OIDC client secret, a Postgres URL with a password
//     in it. The retired `litellm` section carried more of them (a proxy master
//     key, a database URL); `llm_proxy` replaced it and declares no fields at
//     all, which removes the hazard for that section rather than managing it.
//     Credentials belong in the vault
//     (`centry.secrets_*`, see internal/api/v2/secrets), never in a plaintext
//     settings row readable by anyone who can read this table. Even though those
//     sections are already refused as unavailable, `rejectCredentialFields`
//     checks the field spec independently, so a section that becomes writable
//     later cannot quietly acquire a plaintext-secret column.
//
// Both refuse with 400 and NAME the field. Silently dropping a field a caller
// believes it set is the failure mode this unit exists to remove.
//
// ## Authorisation
//
// The administration routes are gated in internal/api/router.go on
// RequireConfigurationAccess: any narrow name a section declares (ADR-0059
// R0.5; the legacy runtime.plugins left with R4.7). The section itself is
// decided here, because the permission depends on the SECTION and route
// middleware cannot see it: config_section_access.go states the rule.
//
// The `prompt_lib` read is deliberately ungated beyond authentication, matching
// the legacy `PromptLibAPI`: the Help Center is a page for every user, and its
// card titles and documentation links are not sensitive. It is restricted to
// the `resources` section by having its own route rather than by a parameter.
//
// ## Mode is stated, never sniffed
//
// `administration` is a STATIC path segment so chi's trie prefers it over the
// `{mode}` pair. A static segment binds no URL parameter, so a handler reading
// `chi.URLParam(r, "mode")` would see `""` on exactly the requests that are
// administration requests. These handlers take the mode as a Go value.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// resourcesSectionID is the only section this platform stores and reads back.
const resourcesSectionID = "resources"

// maxConfigValueBytes bounds one stored value. The links editor is free-text and
// the row is served to every user through the public route below; without a
// bound, one paste turns the Help Center into a multi-megabyte response.
const maxConfigValueBytes = 64 * 1024

// configValuesResponse is the legacy GET shape. `fields_meta` is present
// because the reference client reads it; the per-runtime members the legacy
// runtime puts there (`plugin` and a runtime id) are absent by design — there
// are no such runtimes — and the page does not invent them.
type configValuesResponse struct {
	Values     map[string]any             `json:"values"`
	FieldsMeta map[string]configFieldMeta `json:"fields_meta,omitempty"`
	Saved      bool                       `json:"saved,omitempty"`
	Restart    []map[string]any           `json:"requires_restart,omitempty"`
	// Status is what a section shows next to its values: the Delegation
	// section's pending count and report-window hint (delegation_review.go).
	Status map[string]any `json:"status,omitempty"`
}

type configFieldMeta struct {
	Path            string `json:"path"`
	RequiresRestart bool   `json:"requires_restart"`
}

// AdministrationPluginConfigValues serves
// `GET /console/plugin_config_values/console/{plugin}`.
//
// `{plugin}` is the legacy name for what is really the SECTION id; the
// reference client sends the section id there and this preserves that.
func (h *Handler) AdministrationPluginConfigValues(w http.ResponseWriter, r *http.Request) {
	section, ok := h.resolveWritableSection(w, r, false)
	if !ok {
		return
	}

	stored, err := h.loadSectionValues(r, section.id)
	if err != nil {
		// Never an empty 200: "this section has never been configured" and "the
		// configuration store is unreachable" are different facts and the page
		// must be able to tell them apart.
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "could not read the platform configuration store",
		})
		return
	}

	response := configValuesResponse{
		Values:     mergeSectionValues(section, stored),
		FieldsMeta: sectionFieldsMeta(section),
	}
	if section.id == platformconfig.SectionBreakGlass {
		response.Status = h.breakGlassStatus(stored)
	}
	if section.id == platformconfig.SectionDelegation && h.delegationReview != nil {
		// A status that cannot be read leaves the section as it was: the
		// values are what the page saves, the status only explains them.
		if status, err := h.delegationReviewStatus(r.Context()); err == nil {
			response.Status = status
		}
	}
	writeJSON(w, http.StatusOK, response)
}

// PromptLibResourcesValues serves
// `GET /console/plugin_config_values/prompt_lib/resources` — the Help Center's own
// read, for any authenticated user.
//
// The legacy runtime exposes exactly one section this way (`_PUBLIC_SECTIONS =
// {"resources"}`) and this route is restricted the same way, by being a route
// rather than a parameter: there is no section id a caller could substitute.
func (h *Handler) PromptLibResourcesValues(w http.ResponseWriter, r *http.Request) {
	section, ok := findConfigSection(resourcesSectionID)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "resources section missing"})
		return
	}
	stored, err := h.loadSectionValues(r, resourcesSectionID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "could not read the platform configuration store",
		})
		return
	}
	// No `fields_meta`: this response is consumed by the product UI, not the
	// admin form, and `requires_restart` is an authoring concern.
	writeJSON(w, http.StatusOK, map[string]any{"values": mergeSectionValues(section, stored)})
}

// configSaveBody is the accepted write. The legacy shape, unchanged.
type configSaveBody struct {
	Values map[string]any `json:"values"`
}

// AdministrationPluginConfigValuesSave serves
// `PUT /console/plugin_config_values/console/{plugin}`.
func (h *Handler) AdministrationPluginConfigValuesSave(w http.ResponseWriter, r *http.Request) {
	section, ok := h.resolveWritableSection(w, r, true)
	if !ok {
		return
	}

	var body configSaveBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if body.Values == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "values is required"})
		return
	}

	if status, reason := validateSectionSave(section, body.Values, func() (map[string]any, error) {
		return h.loadSectionValues(r, section.id)
	}); reason != "" {
		writeJSON(w, status, map[string]any{"error": reason})
		return
	}
	// The break-glass caps, ceilings and approval switch (ADR-0059 R2.2a).
	var beforeWrite storeHook
	if section.id == agentmonitoring.Section {
		beforeWrite = prepareAgentMonitoringSave
	}
	if section.id == platformconfig.SectionBreakGlass {
		hook, status, reason := h.prepareBreakGlassSave(r, body.Values)
		if status != 0 {
			writeJSON(w, status, map[string]any{"error": reason})
			return
		}
		beforeWrite = hook
	}

	principal, _ := auth.UserFromContext(r.Context())
	author := principal.Email
	if author == "" {
		author = principal.ID
	}

	if err := h.storeSectionValues(r, section.id, body.Values, author, beforeWrite); err != nil {
		var invalid *codingClientsInvalid
		if errors.As(err, &invalid) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": invalid.reason})
			return
		}
		if errors.Is(err, errAgenticReasonRequired) || errors.Is(err, errCodingClientsReasonRequired) || errors.Is(err, errProjectBackupsReasonRequired) || errors.Is(err, errMaintenanceReasonRequired) || errors.Is(err, errSecretHostsReasonRequired) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "this administration action needs a reason_code", "code": adminaccess.CodeReasonRequired,
			})
			return
		}
		if errors.Is(err, errAgentMonitoringSession) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": err.Error(), "code": string(faults.MonitoringSessionRequired),
			})
			return
		}
		if errors.Is(err, errBreakGlassApprovalOffForbidden) || errors.Is(err, errBreakGlassDelayShortenForbidden) ||
			errors.Is(err, errBreakGlassFormAdminOffForbidden) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "could not write the platform configuration store",
		})
		return
	}
	// The nativepolicy cache also holds the client_telemetry section, which
	// every token response delivers per device kind.
	if section.id == platformconfig.SectionNativeClientPolicy || section.id == platformconfig.SectionClientTelemetry {
		h.invalidateNativeClientPolicy()
	}
	h.lapseWebhookGrantsAfterSave(r, section.id)
	h.invalidateRunSafety(section.id)
	h.invalidateDelegation(section.id)
	h.invalidateApprovalPolicy(section.id)
	h.invalidateContentControls(section.id)
	h.invalidateSecuritySignalOverrides(section.id)
	h.invalidateAgentTools(section.id)
	if section.id == platformconfig.SectionBranding {
		h.invalidateBranding()
		if stored, err := h.loadSectionValues(r, section.id); err == nil {
			h.collectBrandingAssets(r.Context(), stored)
		}
	}

	// Re-READ rather than echo. An echo would make a write that silently failed
	// to persist indistinguishable from one that landed — the exact defect
	// #130/#180 shipped twice.
	stored, err := h.loadSectionValues(r, section.id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "could not read the platform configuration store",
		})
		return
	}

	writeJSON(w, http.StatusOK, configValuesResponse{
		Saved:  true,
		Values: mergeSectionValues(section, stored),
		// Always empty, and honestly so. `requires_restart` in the legacy
		// runtime names the RUNTIMES whose plugins must reload; the only
		// writable section here has no field carrying the flag, and this
		// service has no reload signal to offer even if it did (no reload route
		// is mounted). The page therefore renders no restart bar rather than a
		// button that no-ops.
		Restart: []map[string]any{},
	})
}

// ---------------------------------------------------------------------------
// section resolution
// ---------------------------------------------------------------------------

// configSection is one entry of configSections(), resolved once.
type configSection struct {
	id     string
	fields []map[string]any
	raw    map[string]any
	// legacyPermission is the section's `required_permission`, "" for none:
	// the second half of the legacy path (config_section_access.go).
	legacyPermission string
	// access is the section's area and narrow pair.
	access sectionAccess
}

func findConfigSection(id string) (configSection, bool) {
	for _, raw := range configSections() {
		if gotID, _ := raw["id"].(string); gotID == id {
			return newConfigSection(raw), true
		}
	}
	return configSection{}, false
}

// resolveWritableSection answers 404 for a section that does not exist, 501 with
// the section's own declared reason for one this platform cannot serve, and 403
// when the caller passes on neither path of config_section_access.go: the
// section's narrow permission for the verb (write for a PUT).
//
// The 501 is the correction that matters. Before this unit both verbs answered
// 200 for every section — the GET with schema defaults, the PUT with an empty
// object — so "this deployment does not configure that" and "that is configured
// to its defaults" rendered identically, and a save into a void reported success.
func (h *Handler) resolveWritableSection(w http.ResponseWriter, r *http.Request, write bool) (configSection, bool) {
	id := chi.URLParam(r, "plugin")
	section, ok := findConfigSection(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown configuration section"})
		return configSection{}, false
	}
	// The PERMISSION is checked before the availability is disclosed. Which
	// sections a deployment can and cannot serve is itself information about the
	// deployment, and the caller who may not read a section's values may not read
	// its disposition either.
	if !h.authorizeSection(r, section, write) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "access_denied"})
		return configSection{}, false
	}
	if reason, _ := section.raw["unavailable_reason"].(string); reason != "" {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"error": reason})
		return configSection{}, false
	}
	return section, true
}

// ---------------------------------------------------------------------------
// values
// ---------------------------------------------------------------------------

// mergeSectionValues overlays what is STORED onto what the schema DECLARES.
//
// The overlay direction is the point. Every declared key is present in the
// response whether or not it has ever been written, so the form renders
// completely on a fresh install; and a stored key that the schema no longer
// declares is dropped rather than surfaced, so removing a field from the schema
// removes it from the product rather than leaving an orphan the page cannot edit.
func mergeSectionValues(section configSection, stored map[string]any) map[string]any {
	values := make(map[string]any, len(section.fields))
	for _, field := range section.fields {
		key, _ := field["key"].(string)
		if key == "" {
			continue
		}
		if def, ok := field["default"]; ok {
			values[key] = def
		} else {
			values[key] = nil
		}
		if got, ok := stored[key]; ok {
			values[key] = got
		}
	}
	// The cloud executor's project default follows the saved `enabled`
	// while it was never saved itself (platformconfig's upgrade rule). The
	// form shows that effective value rather than the schema default, so an
	// upgraded deployment's administrator sees the projects are on.
	if section.id == platformconfig.SectionCloudExecutor {
		if _, saved := stored[platformconfig.KeyCloudExecutorProjectDefaultEnabled].(bool); !saved {
			values[platformconfig.KeyCloudExecutorProjectDefaultEnabled] =
				platformconfig.CloudExecutorSettingsFromValues(stored).ProjectDefaultEnabled
		}
	}
	return values
}

func sectionFieldsMeta(section configSection) map[string]configFieldMeta {
	meta := make(map[string]configFieldMeta, len(section.fields))
	for _, field := range section.fields {
		key, _ := field["key"].(string)
		if key == "" {
			continue
		}
		path, _ := field["path"].(string)
		requiresRestart, _ := field["requires_restart"].(bool)
		meta[key] = configFieldMeta{Path: path, RequiresRestart: requiresRestart}
	}
	return meta
}

func (h *Handler) loadSectionValues(r *http.Request, section string) (map[string]any, error) {
	if h.pool == nil {
		return nil, fmt.Errorf("no database pool")
	}
	rows, err := h.pool.Query(r.Context(),
		`SELECT key, value FROM centry.platform_config WHERE section = $1`, section)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	values := make(map[string]any)
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, err
		}
		values[key] = decoded
	}
	return values, rows.Err()
}

// storeSectionValues upserts every supplied key in ONE transaction.
//
// All-or-nothing matters more here than it looks: the page saves a whole section
// at once, so a partial apply would leave a card enabled with the links of the
// card it replaced, and the operator would be looking at a success toast.
//
// beforeWrite, when not nil, runs first in the transaction and may add keys
// to what is stored (the break-glass approval switch); its error rolls the
// save back.
func (h *Handler) storeSectionValues(
	r *http.Request, section string, values map[string]any, author string, beforeWrite storeHook,
) error {
	if h.pool == nil {
		return fmt.Errorf("no database pool")
	}
	ctx := r.Context()
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if beforeWrite != nil {
		extended := make(map[string]any, len(values))
		maps.Copy(extended, values)
		if err := beforeWrite(ctx, tx, extended); err != nil {
			return err
		}
		values = extended
	}

	// The security_signals section as stored before the save: its audit
	// event names the keys the save changed.
	prior, err := readSecuritySignalsPriorTx(ctx, tx, section)
	if err != nil {
		return err
	}
	// The markdown_images section as stored before the save: its audit event
	// says whether the save widened the list.
	imagesPrior, err := readMarkdownImagesPriorTx(ctx, tx, section)
	if err != nil {
		return err
	}

	// The share_links section as stored before the save: its audit event
	// names the keys the save changed.
	shareLinksPrior, err := readShareLinksPriorTx(ctx, tx, section)
	if err != nil {
		return err
	}

	// The delegation section as stored before the save: the second approver
	// setting is audited when a save changes it.
	delegationPrior, err := readDelegationPriorTx(ctx, tx, section)
	if err != nil {
		return err
	}

	// The default_secrets section as stored before the save: the setting that
	// requires a list of allowed hosts is audited when a save changes it.
	secretHostsPrior, err := readSecretHostsPriorTx(ctx, tx, section)
	if err != nil {
		return err
	}

	// The agentic_administration section as stored before the save: its audit
	// event says what the save widened, and a kill switch turned off runs the
	// subscribers once the save has committed.
	agenticPrior, err := readAgenticAdministrationPriorTx(ctx, tx, section)
	if err != nil {
		return err
	}
	// The coding_clients section as stored before the save: its audit event
	// says what the save widened, a resource closed runs the subscribers once
	// the save has committed, and one opened first clears what an earlier
	// switch-off left.
	codingPrior, err := readCodingClientsPriorTx(ctx, tx, section)
	if err != nil {
		return err
	}
	maintenancePrior, err := readMaintenancePriorTx(ctx, tx, section)
	if err != nil {
		return err
	}
	if err := requireMaintenanceReason(ctx, section, maintenancePrior, values); err != nil {
		return err
	}
	if err := requireSecretHostsReason(ctx, section, secretHostsPrior, values); err != nil {
		return err
	}
	if err := validateCodingClientsValues(section, codingPrior, values); err != nil {
		return err
	}
	if err := requireCodingClientsReason(ctx, section, codingPrior, values); err != nil {
		return err
	}
	backupsPrior, err := readProjectBackupsPriorTx(ctx, tx, section)
	if err != nil {
		return err
	}
	if err := requireProjectBackupsReason(ctx, section, backupsPrior, values); err != nil {
		return err
	}
	if section == codingclients.Section {
		if err := codingclients.RunBeforeEnabled(ctx, tx,
			codingclients.OpeningOfSave(codingPrior, values, codingclients.BootState())); err != nil {
			return err
		}
	}
	// A save that widens needs a reason code (ADR-0059 decision 6): the
	// middleware cannot tell without the stored row, so it is asked here.
	if err := requireAgenticReason(ctx, section, agenticPrior, values); err != nil {
		return err
	}
	if section == agenticadmin.Section && agenticadmin.TurnsOn(agenticPrior, values) {
		if err := agenticadmin.RunBeforeEnabled(ctx, tx); err != nil {
			return err
		}
	}

	// Sorted so the statement order is deterministic — two admins saving the
	// same section concurrently take row locks in the same order and cannot
	// deadlock against each other.
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		encoded, err := json.Marshal(values[key])
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
            INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
            VALUES ($1, $2, $3::jsonb, (now() AT TIME ZONE 'UTC'), $4)
            ON CONFLICT (section, key)
            DO UPDATE SET value = EXCLUDED.value, updated_at = (now() AT TIME ZONE 'UTC'), updated_by = EXCLUDED.updated_by
        `, section, key, string(encoded), author); err != nil {
			return err
		}
	}
	// An entry taken off the platform egress allowlist starts its permission
	// trimming window over if it is added back (ADR-0044 decision 5).
	if list, ok := values[platformconfig.KeyWorkerEgressAllowlist]; ok && section == platformconfig.SectionWorkerEgress {
		if err := repos.ForgetPlatformEgressSightingsTx(ctx, tx, stringList(list)); err != nil {
			return err
		}
	}
	// A save that changes the platform preamble is a new revision with its
	// security audit event (ADR-0043 decision 3, shared 0216).
	if err := recordPlatformPreambleTx(ctx, tx, section, values, author); err != nil {
		return err
	}
	// Every security_signals save is one config.changed event (ADR-0058
	// decision 8); a failed append rolls the save back.
	if err := recordSecuritySignalsTx(ctx, tx, section, prior, values, author); err != nil {
		return err
	}
	// Every markdown_images save is one config.changed event; a widening one
	// raises platform.control_disabled (ADR-0058 E3.13). A failed append
	// rolls the save back.
	if err := recordMarkdownImagesTx(ctx, tx, section, imagesPrior, values, author); err != nil {
		return err
	}
	// Every share_links save is one config.changed event.
	if err := recordShareLinksTx(ctx, tx, section, shareLinksPrior, values, author); err != nil {
		return err
	}
	// A delegation save that changes the second approver setting is one
	// config.changed event; turning it off raises platform.control_disabled.
	if err := recordDelegationTx(ctx, tx, section, delegationPrior, values, author); err != nil {
		return err
	}
	// A default_secrets save that changes require_secret_hosts is one
	// config.changed event; turning it off raises platform.control_disabled.
	if err := recordSecretHostsTx(ctx, tx, section, secretHostsPrior, values, author); err != nil {
		return err
	}
	// Every agentic_administration save is one config.changed event; a
	// widening one raises platform.control_disabled (ADR-0064 section 9).
	if err := recordAgenticAdministrationTx(ctx, tx, section, agenticPrior, values, author); err != nil {
		return err
	}
	if err := recordCodingClientsTx(ctx, tx, section, codingPrior, values, author); err != nil {
		return err
	}
	if err := recordProjectBackupsTx(ctx, tx, section, backupsPrior, values, author); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if section == codingclients.Section {
		_ = codingclients.NotifyNarrowed(context.WithoutCancel(ctx),
			codingclients.NarrowingOfSave(codingPrior, values, codingclients.BootState()), slog.Default())
	}
	if section == agenticadmin.Section {
		// The surface reads the section on every call, so it is closed at the
		// next call whatever a subscriber does; the subscribers are the
		// cleanup and never fail a save that has committed.
		_ = agenticadmin.NotifyNarrowed(context.WithoutCancel(ctx),
			agenticadmin.NarrowingOfSave(agenticPrior, values), slog.Default())
	}
	return nil
}

// ---------------------------------------------------------------------------
// validation
// ---------------------------------------------------------------------------

// validateSectionValues returns the empty string when the body may be stored, or
// the sentence the operator is shown. Every refusal names the offending key: a
// configuration form that says only "failed to save" leaves the operator to
// guess which of forty fields the server disliked.
func validateSectionValues(section configSection, values map[string]any) string {
	if section.id == "default_secrets" {
		if reason := validateDefaultSecrets(values); reason != "" {
			return reason
		}
	}
	byKey := make(map[string]map[string]any, len(section.fields))
	for _, field := range section.fields {
		if key, _ := field["key"].(string); key != "" {
			byKey[key] = field
		}
	}

	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		field, known := byKey[key]
		if !known {
			// Refused, not ignored. A caller that believes it set something the
			// schema does not declare has a wrong model of the system, and a 200
			// confirms it.
			return fmt.Sprintf("unknown configuration key for section %q: %q", section.id, key)
		}
		if reason := rejectUnavailableField(key, field); reason != "" {
			return reason
		}
		if reason := rejectCredentialField(key, field); reason != "" {
			return reason
		}
		if reason := validateFieldValue(key, field, values[key]); reason != "" {
			return reason
		}
	}
	return ""
}

// rejectUnavailableField is the FIELD-level twin of the section-level 501.
//
// A section is the wrong granularity when one control in an otherwise working
// section has nothing behind it. `agent_publishing` enforces its block switch
// and its whitelist for real and feeds its categories to the Agents Hub; only
// `publish_validation_rules` is inert, because publish validation here is
// deterministic and has no evaluator for custom criteria to reach. Withholding
// the whole section to disclose that one field would have taken away three
// working controls; accepting the field would have stored a prompt nothing runs.
//
// The refusal is a 400 rather than the section's 501 deliberately: the SECTION
// is implemented, so "not implemented" would be the wrong thing to say about the
// request. What is wrong is the field, and the message names it.
func rejectUnavailableField(key string, field map[string]any) string {
	if reason, _ := field["unavailable_reason"].(string); reason != "" {
		return fmt.Sprintf("%q cannot be set on this platform: %s", key, reason)
	}
	return ""
}

// rejectCredentialField refuses any field the schema marks `format: password`.
//
// Those are an OIDC client secret, a LiteLLM master key and a Postgres URL with
// a password in it. This service already has a vault for exactly that
// (`centry.secrets_key`/`secrets_data`, unit A14's Secrets page); a plaintext
// JSONB column readable by every holder of `runtime.plugins` is not it. The
// check is on the FIELD SPEC rather than on a section list so that a section
// which becomes writable later cannot quietly acquire a plaintext-secret column.
func rejectCredentialField(key string, field map[string]any) string {
	if format, _ := field["format"].(string); format == "password" {
		return fmt.Sprintf(
			"%q is a credential and is refused here: secrets belong in the vault, not in a plaintext platform-configuration row",
			key,
		)
	}
	return ""
}

// forbiddenSplashMarkup names what a `format: "html"` field may not contain.
//
// The list is the executable and document-level half of the client sanitiser's
// forbid-list (apps/elitea-web shared/ui/lib/sanitizeMarkdownHtml.ts), plus the
// two attribute forms that carry script without a tag: an `on…=` handler and a
// `javascript:` URL. Everything here would either run code in the browser of
// every user shown the splash, or reach outside the page the splash is rendered
// into.
//
// WHY BOTH ENDS CHECK. This is not the sanitiser. A rejection here is an
// operator's mistake reported at the moment they can fix it, and it keeps
// executable markup out of a row that outlives every renderer that reads it. A
// renderer still sanitises, because a row written before this check existed —
// or by a future writer that forgets it — must not become a script tag on
// screen. Neither check makes the other redundant.
var forbiddenSplashMarkup = []string{
	"<script", "</script",
	"<style", "</style",
	"<iframe", "<object", "<embed", "<link", "<meta", "<base", "<form",
	"<svg", "<math", "<noscript",
	"javascript:",
	"onerror=", "onload=", "onclick=", "onmouseover=", "onfocus=", "onanimationstart=",
}

// validateSplashHTML refuses executable markup in a `format: "html"` value.
//
// The check is a case-insensitive substring scan and NOT an HTML parse, on
// purpose. A parser here would have to agree exactly with the browser's about
// what a malformed document means, and where they disagreed the browser would
// win — which is the whole class of bypass this kind of check keeps falling to.
// A substring scan over-refuses instead: it will reject the literal text
// "<script" in prose. That is the safe direction for a field whose output is
// injected into every user's page, and an operator who wants to WRITE about a
// script tag has the markdown message field beside this one.
func validateSplashHTML(key, text string) string {
	lowered := strings.ToLower(text)
	for _, forbidden := range forbiddenSplashMarkup {
		if strings.Contains(lowered, forbidden) {
			return fmt.Sprintf(
				"%q must not contain %q: the splash body is rendered in the browser of every user "+
					"the maintenance window refuses, so it carries no script, style, frame or "+
					"document-level markup",
				key, forbidden,
			)
		}
	}
	return ""
}

func validateFieldValue(key string, field map[string]any, value any) string {
	declared, _ := field["type"].(string)

	if strings.HasSuffix(key, "_links") {
		return validateLinks(key, value)
	}

	switch declared {
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Sprintf("%q must be a boolean", key)
		}
	case "string":
		text, ok := value.(string)
		if !ok {
			return fmt.Sprintf("%q must be a string", key)
		}
		if len(text) > maxConfigValueBytes {
			return fmt.Sprintf("%q is too long", key)
		}
		if format, _ := field["format"].(string); format == "guid" {
			// Empty is "not chosen". Anything else is the lower-case GUID of an
			// object: a number or other text names nothing.
			if _, ok := objectids.Param[objectids.ObjectID](text); !ok && text != "" {
				return fmt.Sprintf("%q must be a GUID", key)
			}
		}
		if format, _ := field["format"].(string); format == "html" {
			if reason := validateSplashHTML(key, text); reason != "" {
				return reason
			}
		}
		if allowed, ok := field["enum"].([]string); ok && len(allowed) > 0 {
			for _, candidate := range allowed {
				if candidate == text {
					return ""
				}
			}
			return fmt.Sprintf("%q must be one of: %s", key, strings.Join(allowed, ", "))
		}
	case "integer", "number":
		if _, ok := value.(float64); !ok {
			return fmt.Sprintf("%q must be a number", key)
		}
	case "array":
		entries, ok := value.([]any)
		if !ok {
			return fmt.Sprintf("%q must be an array", key)
		}
		return validateArrayItems(key, field, entries)
	case "object":
		entries, ok := value.(map[string]any)
		if !ok {
			return fmt.Sprintf("%q must be an object", key)
		}
		return validateObjectEntries(key, field, entries)
	}
	return ""
}

// Bounds on a map-valued field. `blocked_tools` and `sensitive_tools` are the
// only two, and both are read on paths that run per request and per agent
// execution — the toolkit catalogue and the agent tool freeze. An unbounded map
// is therefore not merely untidy: it is a cost every caller pays forever, paid
// once by whoever pasted it.
//
// The numbers are generous against the real shape of the data. The pinned SDK
// registry has 52 toolkit types, and the largest of them declares well under a
// hundred tools.
const (
	maxConfigObjectKeys      = 256
	maxConfigObjectListItems = 512
)

// validateObjectEntries checks a map-valued field against the element type its
// `additionalProperties` declares.
//
// This is `validateArrayItems`' argument one level up, and it applies with more
// force here. Both map fields are read back by code that type-asserts as it
// walks — `Values.StringLists` skips a value that is not an array and skips an
// element that is not a string — so `{"github": "create_issue"}` (a string where
// a list belongs) would be accepted, persisted, echoed by the GET, rendered in
// the form, and silently ignored by every consumer. The operator would have
// every reason to believe they had blocked that tool.
//
// The KEY is left unconstrained on purpose: it is a toolkit identifier, and the
// matching layer canonicalises it and drops what canonicalises to nothing
// (internal/domain/guardrails). Refusing an unknown toolkit name here would also
// refuse a toolkit type that a later SDK revision adds, and refusing `"*"` would
// refuse the wildcard the sensitive-tool map legitimately uses.
func validateObjectEntries(key string, field map[string]any, entries map[string]any) string {
	if len(entries) > maxConfigObjectKeys {
		return fmt.Sprintf("%q has too many entries (limit %d)", key, maxConfigObjectKeys)
	}

	additional, _ := field["additionalProperties"].(map[string]any)
	valueType, _ := additional["type"].(string)
	if valueType == "" {
		return ""
	}

	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		switch valueType {
		case "array":
			items, ok := entries[name].([]any)
			if !ok {
				return fmt.Sprintf("%q[%q] must be an array", key, name)
			}
			if len(items) > maxConfigObjectListItems {
				return fmt.Sprintf("%q[%q] has too many entries (limit %d)", key, name, maxConfigObjectListItems)
			}
			if reason := validateArrayItems(fmt.Sprintf("%s[%q]", key, name), additional, items); reason != "" {
				return reason
			}
		case "string":
			if _, ok := entries[name].(string); !ok {
				return fmt.Sprintf("%q[%q] must be a string", key, name)
			}
		}
	}
	return ""
}

// validateArrayItems checks an array against the element type its field
// declares, when it declares one.
//
// This matters more than a generic "must be an array" because both of the arrays
// this page writes are read back by code that TYPE-ASSERTS the elements and
// skips what does not match: `AgentCategories` takes `e.(string)` and
// `publishBlockedFor` takes `float64`. Storing `{"agent_categories": [{"n":1}]}`
// would therefore be accepted, persisted, echoed back by the GET, shown in the
// form — and silently ignored by the only consumer. That is the "saves into a
// void" failure at one level down, and the operator would have every reason to
// believe the category existed.
//
// A field that declares no `items` type (none does today, but the Configuration
// page's `blocked_toolkits` would if it were writable) is left unconstrained
// rather than guessed at.
func validateArrayItems(key string, field map[string]any, entries []any) string {
	items, _ := field["items"].(map[string]any)
	itemType, _ := items["type"].(string)

	for index, entry := range entries {
		switch itemType {
		case "string":
			text, ok := entry.(string)
			if !ok {
				return fmt.Sprintf("%q[%d] must be a string", key, index)
			}
			if format, _ := items["format"].(string); format == "guid" {
				if _, ok := objectids.Param[objectids.ObjectID](text); !ok {
					return fmt.Sprintf("%q[%d] must be a GUID", key, index)
				}
			}
		case "integer":
			// JSON numbers decode as float64. An integer field that was sent
			// 1.5 is a different mistake from one sent "1", and both are
			// refused, but the message is the same: this is a project id.
			number, ok := entry.(float64)
			if !ok || number != float64(int64(number)) {
				return fmt.Sprintf("%q[%d] must be an integer", key, index)
			}
		}
	}
	return ""
}

// validateLinks is the security boundary of the one writable section.
//
// These entries are rendered as anchors on the Help Center, to every
// authenticated user on the platform. A `javascript:` href there is stored XSS
// with an administrator's blessing, and `data:text/html,…` is the same attack
// wearing a different scheme. Only http and https are accepted, and the refusal
// names the scheme so an operator who pasted a `mailto:` learns why.
//
// Note what is deliberately NOT checked: the HOST. These links are followed by
// the user's browser, not fetched by the server, so an internal hostname here is
// a broken link rather than SSRF — and blocking private ranges would break the
// on-premises deployments whose documentation genuinely lives on an intranet.
func validateLinks(key string, value any) string {
	entries, ok := value.([]any)
	if !ok {
		return fmt.Sprintf("%q must be an array of links", key)
	}
	if len(entries) > 64 {
		return fmt.Sprintf("%q has too many links", key)
	}
	for index, entry := range entries {
		link, ok := entry.(map[string]any)
		if !ok {
			return fmt.Sprintf("%q[%d] must be an object with title and url", key, index)
		}
		title, _ := link["title"].(string)
		if len(title) > 512 {
			return fmt.Sprintf("%q[%d] title is too long", key, index)
		}
		rawURL, _ := link["url"].(string)
		if strings.TrimSpace(rawURL) == "" {
			continue
		}
		if len(rawURL) > 2048 {
			return fmt.Sprintf("%q[%d] url is too long", key, index)
		}
		parsed, err := url.Parse(strings.TrimSpace(rawURL))
		if err != nil {
			return fmt.Sprintf("%q[%d] url could not be parsed", key, index)
		}
		scheme := strings.ToLower(parsed.Scheme)
		if scheme != "http" && scheme != "https" {
			return fmt.Sprintf(
				"%q[%d] url must use http or https; %q links are refused because they execute in every user's browser",
				key, index, scheme,
			)
		}
	}
	return ""
}

// stringList reads a JSON list of strings; anything else is left out.
func stringList(value any) []string {
	var out []string
	switch list := value.(type) {
	case []any:
		for _, item := range list {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
	case []string:
		out = append(out, list...)
	}
	return out
}

// errConfigStoreRead is the sentence of a save that could not read the stored
// section it has to judge the new values against.
const errConfigStoreRead = "could not read the platform configuration store"

// validateSectionSave is every check of a save that needs no write: the schema,
// the section's own grammar and ranges, and the rules that compare the new
// values with the stored section. It answers the status and the sentence of the
// first refusal, "" when the values may be stored. stored reads the section as
// it is now, and is asked only by the sections whose rules need it.
//
// The route's handler and the plan tool of the administration MCP endpoint both
// call it, so a plan refuses a value for the reason the console would.
func validateSectionSave(section configSection, values map[string]any, stored func() (map[string]any, error)) (int, string) {
	if reason := validateSectionValues(section, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The branding section carries field rules the schema cannot express
	// (a hue, an asset path); they apply through this door as well as the
	// typed one, so neither editor can store what the other refuses.
	if section.id == platformconfig.SectionBranding {
		if reason := validateBrandingValues(values); reason != "" {
			return http.StatusBadRequest, reason
		}
	}

	if section.id == platformconfig.SectionChatDiscovery {
		if reason := validateChatDiscoveryValues(values); reason != "" {
			return http.StatusBadRequest, reason
		}
	}

	// The native client policy's ranges and version grammar (ADR-0025 WP4).
	if section.id == platformconfig.SectionNativeClientPolicy {
		if reason := validateNativeClientPolicyValues(values); reason != "" {
			return http.StatusBadRequest, reason
		}
	}

	// The client telemetry enumerations (ADR-0058 §12, E9.1a).
	if section.id == platformconfig.SectionClientTelemetry {
		if reason := platformconfig.ValidateClientTelemetryValues(values); reason != "" {
			return http.StatusBadRequest, reason
		}
	}

	// The worker egress allowlist's grammar (ADR-0044 decision 2).
	if section.id == platformconfig.SectionWorkerEgress {
		if reason := validateWorkerEgressValues(values); reason != "" {
			return http.StatusBadRequest, reason
		}
	}

	// The Code package allowlist's grammar (#2969).
	if section.id == platformconfig.SectionCodePackages {
		if reason := platformconfig.ValidateCodePackageValues(values); reason != "" {
			return http.StatusBadRequest, reason
		}
		// A save is a per-key upsert: judge mirror mode on the stored
		// values the save leaves in place too (#3490), so it cannot end in
		// `mirror` with no usable registry.
		stored, err := stored()
		if err != nil {
			return http.StatusInternalServerError, errConfigStoreRead
		}
		if reason := platformconfig.ValidateCodePackageMirrorResult(stored, values); reason != "" {
			return http.StatusBadRequest, reason
		}
	}

	// The cloud browser policy's modes and ranges (ADR-0049, #1596).
	if section.id == platformconfig.SectionBrowser {
		if reason := validateBrowserValues(values); reason != "" {
			return http.StatusBadRequest, reason
		}
	}

	// The remote agent policy (ADR-0044 decision 4).
	if section.id == platformconfig.SectionRemoteAgents {
		if reason := validateRemoteAgentsValues(values); reason != "" {
			return http.StatusBadRequest, reason
		}
	}

	// The connector catalogue mode (ADR-0044 decision 1).
	if section.id == platformconfig.SectionCatalogue {
		if reason := validateCatalogueValues(values); reason != "" {
			return http.StatusBadRequest, reason
		}
	}

	// The entitlement export SCIM allowlist (ADR-0044 decision 5).
	if section.id == platformconfig.SectionEntitlementExport {
		if reason := validateEntitlementExportValues(values); reason != "" {
			return http.StatusBadRequest, reason
		}
	}

	// The run-safety sections' ranges (ADR-0041 decision 3, ADR-0042
	// decision 5).
	if reason := validateRunSafetyValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The agent lifecycle tier table's floors (ADR-0040 decision 3).
	if reason := validateAgentLifecycleValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The delegation policy's depth range and mode (ADR-0044 decision 3).
	if reason := validateDelegationValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The unattended approval action and wait (ADR-0041 decision 5).
	if reason := validateApprovalsValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The approval policy's categories and tiers (ADR-0041 decision 5).
	if reason := validateApprovalPolicyValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The content controls' bounds, opt-out types and rule tiers (ADR-0043
	// decisions 3 and 4).
	if reason := validateContentControlsValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The clients' image host list: its mode and host grammar (ADR-0058
	// E3.13).
	if reason := validateMarkdownImagesValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The agentic administration limits: never above their ceilings (ADR-0064
	// section 9).
	if reason := validateAgenticAdministrationValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The agents ceilings' range and tool keys (ADR-0050 decision 3).
	if reason := validateAgentToolsValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The proactive agents' maximums (ADR-0050 decision 2).
	if reason := validateProactivityValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The circuit breaker's ranges and resume rules (ADR-0041 decision 2).
	if reason := validateCircuitBreakerValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}
	// The credential review policy's ranges (ADR-0044 decision 5).
	if reason := validateCredentialReviewValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}

	// The security signal categories, overrides, window and enumerations
	// (ADR-0058 decision 8).
	if reason := validateSecuritySignalsValues(section.id, values); reason != "" {
		return http.StatusBadRequest, reason
	}

	// The agent monitoring caps and the switch (ADR-0040 Amendment 1).
	if section.id == agentmonitoring.Section {
		stored, err := stored()
		if err != nil {
			return http.StatusInternalServerError, errConfigStoreRead
		}
		if reason := validateAgentMonitoringValues(section.id, stored, values); reason != "" {
			return http.StatusBadRequest, reason
		}
	}
	return 0, ""
}
