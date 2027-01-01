package applications

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerruncaps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentmemory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agenttype"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/internaltools"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/ownership"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/projectskills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/entitylimits"
)

type Handler struct {
	repo applications.Repository
	pool *pgxpool.Pool
	// runCaps refuses an author's meta.run_caps above the agent's tier caps
	// (run_caps.go); nil accepts them.
	runCaps *workerruncaps.Checker
	// reasoningModels reads the catalogue for the save-time thinking rules
	// (reasoning.go); nil applies the value check only.
	reasoningModels ReasoningModelCatalog
	// memoryAuto limits meta.memory.write auto to the agent's risk tier
	// (memory_auto.go); nil accepts it for every tier.
	memoryAuto MemoryAutoGate
	// audit records a change of "Use project skills" (project_skills.go);
	// nil records nothing.
	audit audit.Recorder
	// toolkitSettings decides what of an attached toolkit's settings a version
	// read serves (tool_settings.go); nil withholds every typed value.
	toolkitSettings ToolkitSettingsExporter
}

func NewHandler(repo applications.Repository, pool ...*pgxpool.Pool) *Handler {
	h := &Handler{repo: repo}
	if len(pool) > 0 {
		h.pool = pool[0]
	}
	return h
}

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Get("/", h.List)
	r.Post("/", h.Create)
	r.Get("/{applicationID}", h.Get)
	r.Put("/{applicationID}", h.Update)
	r.Delete("/{applicationID}", h.Delete)
	r.Get("/{applicationID}/versions", h.ListVersions)
	r.Get("/{applicationID}/versions/{versionID}", h.GetVersion)
	return r
}

func (h *Handler) GetDefaultVersion(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	applicationID := chi.URLParam(r, "applicationID")
	if refuseMalformedIDs(w, applicationID, "") {
		return
	}

	versions, err := h.repo.ListVersions(r.Context(), projectID, applicationID)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	// Same resolution order as the UI's own selectDefaultVersion
	// (apps/elitea-web/src/entities/version/model/selectors.ts): the version
	// recorded in the application's meta.default_version_id, else the
	// well-known unnamed-default version "base", else the newest.
	for _, v := range versions {
		if v.IsDefault {
			writeJSON(w, http.StatusOK, v)
			return
		}
	}
	for _, v := range versions {
		if v.Name == defaultVersionName {
			writeJSON(w, http.StatusOK, v)
			return
		}
	}

	if len(versions) > 0 {
		writeJSON(w, http.StatusOK, versions[0])
		return
	}

	apierr.Write(w, apierr.NotFound("no versions found"))
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")

	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		apierr.Write(w, apierr.BadRequest("invalid list query"))
		return
	}
	req, err := parseApplicationList(values)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	req.ProjectID = projectID

	resp, err := h.repo.List(r.Context(), req)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	applicationID := chi.URLParam(r, "applicationID")
	if refuseMalformedIDs(w, applicationID, "") {
		return
	}

	app, err := h.repo.Get(r.Context(), projectID, applicationID)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	versions, defaultVersionID := h.getVersions(r.Context(), projectID, applicationID)
	result := map[string]any{
		"id":          app.ID,
		"name":        app.Name,
		"description": app.Description,
		"icon":        app.Icon,
		// The owning PROJECT (#533). `applications.owner_id` holds the project,
		// which is what the legacy route answers here as well.
		"owner_id":   app.OwnerID,
		"created_at": app.CreatedAt,
		"versions":   versions,
		// `meta` carries the one key this service actually records on an
		// application: which of its versions is the default
		// (repos/applications.go's defaultVersionMetaKey, written by
		// SetDefaultVersion).
		//
		// The write half of that has existed since #147 and the read half did
		// not, so nothing a client could fetch ever said which version was the
		// default: the version bar in the web app remembered the id it had just
		// set and lost it on reload. Emitted ALWAYS, and as the empty string
		// when no default is recorded, because "" and a missing `meta` are
		// different answers — the first is "no default recorded", the second is
		// "this response cannot tell you", and it was the second that made the
		// affordance guess.
		"meta": map[string]any{"default_version_id": defaultVersionID},
	}

	// Include version_details for the DEFAULT version (the one meta names,
	// else "base", else the first listed) — the same rule as GetDefaultVersion
	// and the web's selectDefaultVersion. It used to be versions[0], so an
	// agent page opened without a version in the URL showed whichever version
	// sorted first, not the default (issue 1568).
	if id := detailVersionID(versions); id != "" {
		vd, err := h.fetchVersionDetails(r.Context(), projectID, applicationID, id)
		if err != nil {
			apierr.Write(w, err)
			return
		}
		if vd != nil {
			result["version_details"] = vd
		}
	}

	writeJSON(w, http.StatusOK, result)
}

// detailVersionID is the id of the version whose details Get embeds: the one
// flagged is_default (derived from meta.default_version_id), else the one named
// "base", else the first listed; "" for an empty list. Only a version whose id
// is a version GUID counts, as in the web's defaultRunVersionId and the
// desktop host's default_version_of, so a row with a blank or malformed id
// is never the answer and the three clients cannot pick different versions.
func detailVersionID(versions []map[string]any) string {
	var usable []map[string]any
	for _, version := range versions {
		id, _ := version["id"].(string)
		if _, ok := objectids.Param[objectids.ApplicationVersionID](id); ok {
			usable = append(usable, version)
		}
	}
	for _, version := range usable {
		if isDefault, _ := version["is_default"].(bool); isDefault {
			return version["id"].(string)
		}
	}
	for _, version := range usable {
		if name, _ := version["name"].(string); name == defaultVersionName {
			return version["id"].(string)
		}
	}
	if len(usable) > 0 {
		return usable[0]["id"].(string)
	}
	return ""
}

// getVersions returns the application's version summaries and the id of the
// version its `meta.default_version_id` names ("" when none is recorded).
//
// The default is joined in rather than fetched separately so the flag on each
// row and the id the caller is told about come from ONE read of the
// applications row: two reads could disagree, and a client that trusted the
// per-row flag over the id (or the other way round) would render a version bar
// that contradicts itself.
//
// `is_default` is derived here, not stored: application_versions has no such
// column, and the fact lives on the owning applications row. That is the same
// derivation repos/applications.go's scanVersion applies — this hand-written
// projection exists only because Get needs the summary shape, not the full
// Version.
//
// LEFT JOIN, not JOIN: this reads a version LIST, and an inner join would make
// a missing applications row silently shorten it. "The default is unknown" is
// the right degradation for that; "these versions do not exist" is not.
//
// The row carries FOUR fields the legacy `ApplicationVersionListModel`
// (legacy/plugins/elitea_core/models/pd/version.py) does not agree with, and
// each stays for a caller that reads it:
//
//   - `instructions` and `meta` — the legacy model HAD them and this projection
//     dropped them (#844). Restored above.
//   - `agent_type` — the legacy model excluded it; elitea-web reads it off the
//     summary to shape the version dropdown (apps/elitea-web/src/pages/agents/
//     lib/editApplicationMappers.ts `toVersionSummaries`, and its pipeline
//     twin).
//   - `is_default` — the legacy model had no such concept; elitea-web reads it
//     to mark the default in the version bar on FIRST render (the same two
//     mappers, and features/agents/model/useVersionBarCommands.ts).
//
// So neither is dead weight, and dropping either to match the legacy model
// would blank a control that works today.
// Issue 940/A11 (ELITEA-3278): the version-selector dropdown's search box
// filters by creator as well as by name, which needs the creator's
// name/email ON the list row — not just `author_id`. `fetchVersionDetails`
// below already joins `public.auth_core__user` for exactly this reason (its
// own comment: "The name a user saw beside a version therefore survived
// until the page was refreshed and then became an id"); this projection
// gets the identical join rather than inventing a second resolution path.
//
// `ApplicationVersionSummary` (api/openapi/v2.yaml) does not model `author`
// — same as `is_default` below it: adding a field to a generated schema
// ripples through two codegens and several pinned gates, so the field rides
// on the response ahead of the schema, and the frontend reads it off the
// wire with a narrow cast (see `editApplicationMappers.ts`'s `readIsDefault`
// for the established precedent this follows).
func (h *Handler) getVersions(ctx context.Context, projectID, applicationID string) ([]map[string]any, string) {
	s, ok := tenantSchema(projectID)
	if !ok {
		return []map[string]any{}, ""
	}
	q := fmt.Sprintf(`SELECT v.id, v.name, v.status, v.agent_type, v.created_at,
		COALESCE(v.instructions, ''), COALESCE(v.meta::text, '{}'),
		COALESCE(a.meta->>'`+defaultVersionMetaKey+`', ''),
		v.author_id, COALESCE(u.email, ''), COALESCE(u.name, '')
		FROM %s.application_versions v
		LEFT JOIN %s.applications a ON a.id = v.application_id
		LEFT JOIN public.auth_core__user u ON u.id = v.author_id
		WHERE v.application_id = $1 ORDER BY v.created_at, v.id`, s, s)
	rows, err := h.pool.Query(ctx, q, applicationID)
	if err != nil {
		return []map[string]any{}, ""
	}
	defer rows.Close()

	var versions []map[string]any
	var defaultVersionID string
	for rows.Next() {
		var id objectids.ApplicationVersionID
		var name, status, agentType, instructions, rowDefaultVersionID string
		var metaJSON []byte
		var createdAt any
		var authorID *objectids.UserID
		var authorEmail, authorName string
		if err := rows.Scan(&id, &name, &status, &agentType, &createdAt,
			&instructions, &metaJSON, &rowDefaultVersionID,
			&authorID, &authorEmail, &authorName); err != nil {
			continue
		}
		// COALESCE'd above, so this is always a JSON document. A `meta` that
		// failed to decode would leave `any(nil)`, which marshals to `null` —
		// the same answer a NULL column gives, and never a truncated object.
		var meta any
		_ = json.Unmarshal(metaJSON, &meta)
		defaultVersionID = rowDefaultVersionID
		versionID := id.String()
		row := map[string]any{
			"id":         versionID,
			"name":       name,
			"status":     status,
			"agent_type": agentType,
			"created_at": createdAt,
			// `instructions` and `meta` are the two fields the legacy
			// `ApplicationVersionListModel` carried on every summary and this
			// projection dropped (#844). A client that read the prompt text off
			// the version LIST — which is what the summary is for, and what the
			// legacy export/import suite reads — got `null` for it on every
			// version, on a response that otherwise looked complete.
			"instructions": instructions,
			"meta":         meta,
			// Compared against the empty string as well as the row id so an
			// application with no default recorded flags no version, rather
			// than flagging one whose id happens to stringify to "".
			"is_default": rowDefaultVersionID != "" && rowDefaultVersionID == versionID,
		}
		// Absent (not present-with-nulls) when the row genuinely has no author —
		// same convention `versionDetailsResponse` already uses for the single-
		// version read, so "no author" and "an author the join could not
		// resolve" (empty name/email, id still present) stay distinguishable.
		if authorID != nil {
			row["author"] = map[string]any{
				"id": authorID.String(), "email": authorEmail, "name": authorName,
			}
		}
		versions = append(versions, row)
	}
	if versions == nil {
		versions = []map[string]any{}
	}
	return versions, defaultVersionID
}

// fetchVersionDetails returns full version details for a single version, or nil on error.
// fetchVersionDetails is the version detail, nil (and no error) when the
// version does not exist, or an error a read that must not be dropped
// returned (the legacy sub-agent rows on a legacy-migrated tenant).
func (h *Handler) fetchVersionDetails(ctx context.Context, projectID, applicationID, versionID string) (map[string]any, error) {
	if h.pool == nil {
		version, err := h.repo.GetVersion(ctx, projectID, applicationID, versionID)
		if err != nil {
			return nil, nil
		}
		b, _ := json.Marshal(version)
		var m map[string]any
		// b is from json.Marshal above — cannot fail
		_ = json.Unmarshal(b, &m)
		return m, nil
	}

	s, ok := tenantSchema(projectID)
	if !ok {
		return nil, nil
	}

	var id objectids.ApplicationVersionID
	var appID objectids.ApplicationID
	var name, status, agentType string
	var instructions, welcomeMsg *string
	var llmSettingsJSON, metaJSON, startersJSON, pipelineSettingsJSON []byte
	var createdAt interface{}
	var authorID *objectids.UserID
	var authorEmail, authorName string
	var soulJSON, avatarPackJSON *string

	// The author is JOINED here rather than left to the caller. The write
	// echo answers an `author` object — `{id, email, name}`, built by
	// versionDetailsResponse — and this read, which is the agent editor's own
	// RELOAD of the row it has just written, answered `author_id` and nothing
	// else. The name a user saw beside a version therefore survived until the
	// page was refreshed and then became an id, and every other reader that
	// attributes a version (moderation, publish) had to make a second request
	// for the same three fields the write already knew.
	err := h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT v.id, v.application_id, v.name, v.status, v.created_at,
			v.agent_type, v.instructions, v.welcome_message,
			COALESCE(v.llm_settings::text, '{}'), COALESCE(v.meta::text, '{}'),
			COALESCE(v.conversation_starters::text, '[]'),
			COALESCE(v.pipeline_settings::text, '{}'),
			v.author_id, COALESCE(u.email, ''), COALESCE(u.name, ''),
			v.soul::text, v.avatar_pack::text
		FROM %s.application_versions v
		LEFT JOIN public.auth_core__user u ON u.id = v.author_id
		WHERE v.application_id = $1 AND v.id = $2`, s), applicationID, versionID).Scan(
		&id, &appID, &name, &status, &createdAt,
		&agentType, &instructions, &welcomeMsg,
		&llmSettingsJSON, &metaJSON, &startersJSON, &pipelineSettingsJSON,
		&authorID, &authorEmail, &authorName, &soulJSON, &avatarPackJSON,
	)
	if err != nil {
		return nil, nil
	}

	var llmSettings, meta, starters, pipelineSettings any
	// JSON was read from DB via COALESCE — cannot produce invalid JSON
	_ = json.Unmarshal(llmSettingsJSON, &llmSettings)
	_ = json.Unmarshal(metaJSON, &meta)
	_ = json.Unmarshal(startersJSON, &starters)
	_ = json.Unmarshal(pipelineSettingsJSON, &pipelineSettings)

	instrVal := ""
	if instructions != nil {
		instrVal = *instructions
	}
	welcomeVal := ""
	if welcomeMsg != nil {
		welcomeVal = *welcomeMsg
	}

	tools := make([]map[string]any, 0)
	toolRows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT etm.tool_id, etm.entity_type, COALESCE(etm.selected_tools::text, '{}'),
			t.name, t.type, t.settings, etm.keep_ready
		FROM %s.entity_tool_mapping etm
		LEFT JOIN %s.elitea_tools t ON t.id = etm.tool_id
		WHERE etm.entity_version_id = $1
		ORDER BY etm.id`, s, s), versionID)
	if err == nil {
		defer toolRows.Close()
		for toolRows.Next() {
			var toolID objectids.ToolkitID
			var entityType, selectedToolsStr string
			var tName, tType *string
			var tConfig []byte
			var keepReady bool
			if err := toolRows.Scan(&toolID, &entityType, &selectedToolsStr, &tName, &tType, &tConfig, &keepReady); err != nil {
				continue
			}
			var selectedTools any
			// selectedToolsStr is COALESCE'd DB JSON — cannot fail
			_ = json.Unmarshal([]byte(selectedToolsStr), &selectedTools)
			var config map[string]any
			if tConfig != nil {
				// tConfig is DB-stored JSON — cannot fail
				_ = json.Unmarshal(tConfig, &config)
			}
			tool := map[string]any{
				"id":             toolID,
				"tool_id":        toolID,
				"entity_type":    entityType,
				"selected_tools": selectedTools,
			}
			if tName != nil {
				tool["name"] = *tName
			}
			if tType != nil {
				tool["type"] = *tType
			}
			if keepReady {
				// "Keep ready" (ADR-0073), only when on: absent reads as off.
				tool["keep_ready"] = true
			}
			if config != nil {
				tool["config"] = config
			}
			tools = append(tools, tool)
		}
	}

	authorIDStr := ""
	if authorID != nil {
		authorIDStr = authorID.String()
	}

	legacyTools, err := legacyApplicationTools(ctx, h.pool, s, versionID, map[string]any{"author_id": authorIDStr})
	if err != nil {
		return nil, err
	}
	tools = append(tools, legacyTools...)
	h.withholdToolSecrets(ctx, tools)

	variables := make([]map[string]any, 0)
	varRows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT name, COALESCE(value, '')
		FROM %s.application_variables
		WHERE application_version_id = $1
		ORDER BY id`, s), versionID)
	if err == nil {
		defer varRows.Close()
		for varRows.Next() {
			var vName, vValue string
			if err := varRows.Scan(&vName, &vValue); err != nil {
				continue
			}
			variables = append(variables, map[string]any{
				"name":  vName,
				"value": vValue,
			})
		}
	}

	// #345 — this key was the literal `[]any{}` on every read. The editor
	// reloads through here, so a tag a user saved came back missing and the
	// control blanked itself. The rows exist; nothing read them.
	tags := h.versionTagsOrEmpty(ctx, s, versionID)

	// #898 — `notes` is stored inside `meta` and served beside it as well.
	notes := notesFromMeta(meta)

	detail := map[string]any{
		"id":                    id.String(),
		"application_id":        appID.String(),
		"name":                  name,
		"status":                status,
		"created_at":            createdAt,
		"agent_type":            agentType,
		"instructions":          instrVal,
		"welcome_message":       welcomeVal,
		"soul":                  soulValue(soulJSON),
		"avatar_pack":           avatarPackValue(avatarPackJSON),
		"notes":                 notes,
		"llm_settings":          llmSettings,
		"meta":                  meta,
		"discovery_off":         discoveryOffOf(meta),
		"conversation_starters": starters,
		"pipeline_settings":     pipelineSettings,
		"author_id":             authorIDStr,
		"tools":                 tools,
		"tags":                  tags,
		"variables":             variables,
	}
	// The same object the write echo carries, so a reload of a version reads
	// the way the save of it did. `application_versions.author_id` is NOT
	// NULL, so the key is absent only for a row written outside this schema's
	// rules; when the join finds no account the id is still answered and the
	// two name fields are empty, which says "this author is gone" rather than
	// "this version has no author".
	if authorID != nil {
		detail["author"] = map[string]any{
			"id": authorIDStr, "email": authorEmail, "name": authorName,
		}
	}
	h.addWeakDescription(ctx, s, applicationID, detail)
	return detail, nil
}

// principal resolves the owning auth_core__user id of the authenticated
// caller. Every route reaching this handler is inside the authenticated group
// (internal/api/router.go), so a missing principal is a composition error, not
// an anonymous caller — it is refused rather than defaulted to user 1, which
// is what made every application in the prototype owned by user 1 regardless
// of who created it. Token principals resolve to their owning user;
// auth.User.OwningUserID never accepts a token id as an author.
func principal(r *http.Request) (auth.User, objectids.UserID, bool) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return auth.User{}, objectids.UserID{}, false
	}
	ownerID, ok := user.OwningUserID()
	if !ok {
		return auth.User{}, objectids.UserID{}, false
	}
	return user, ownerID, true
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	if _, ok := tenantSchema(projectID); !ok {
		apierr.Write(w, apierr.NotFound("project not found"))
		return
	}
	user, ownerID, ok := principal(r)
	if !ok {
		apierr.Write(w, apierr.Unauthorized("an authenticated principal is required"))
		return
	}
	userID := ownerID.String()

	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}

	if err := entitylimits.CheckBody(body); err != nil {
		apierr.Write(w, err)
		return
	}

	authorID, err := ownership.NewUserID(ownerID)
	if err != nil {
		apierr.Write(w, apierr.Unauthorized("an authenticated principal is required"))
		return
	}
	req := applications.CreateRequest{
		ProjectID:   projectID,
		Name:        strVal(body, "name"),
		Description: strVal(body, "description"),
		Type:        strVal(body, "type"),
		Icon:        strVal(body, "icon"),
		AuthorID:    authorID,
	}

	// The legacy runtime creates the first version alongside the application,
	// and so does the repository — in one transaction. An application with no
	// version row is invisible to List (which INNER JOINs application_versions)
	// and cannot be opened in the agent editor, so a half-created agent must
	// not commit.
	var initialVariables []any
	var initialTags []any
	if versions, ok := body["versions"].([]any); ok && len(versions) > 0 {
		// Every entry is checked, not just the one that seeds the agent.
		if err := checkVersionNames(versions); err != nil {
			apierr.Write(w, err)
			return
		}
		if vBody, ok := versions[0].(map[string]any); ok {
			// Validate model_project_id if llm_settings provided
			if llm, ok := vBody["llm_settings"].(map[string]any); ok {
				if mpid, ok := llm["model_project_id"].(string); ok && mpid != "" && mpid != projectID {
					// Text that is not a project GUID names no project.
					if _, known := objectids.Param[objectids.ProjectID](mpid); !known {
						apierr.Write(w, apierr.BadRequest("invalid model_project_id: project not found"))
						return
					}
				}
			}
			if !checkAgentType(w, vBody, "") {
				return
			}
			if err := validateConversationStarters(vBody["conversation_starters"]); err != nil {
				apierr.Write(w, err)
				return
			}
			// #898 — the same ceiling the save path applies, on create.
			if _, _, notesErr := validateNotes(vBody); notesErr != nil {
				apierr.Write(w, notesErr)
				return
			}
			if !h.checkRunCaps(w, r, projectID, "", vBody) || !h.checkMemoryAuto(w, r, projectID, "", vBody) {
				return
			}
			if !checkOutputContracts(w, vBody, bodyAgentType(vBody, "")) || !checkProjectSkillsSetting(w, vBody) {
				return
			}
			llm, _ := vBody["llm_settings"].(map[string]any)
			if !h.checkReasoningSetting(w, r, projectID, llm, true) {
				return
			}
			req.InitialVersion = versionFromBody(vBody, ownerID)
			// ADR-0050 decision 1b: memory is on for a new agent (and off
			// for every agent saved before, which has no block).
			if req.InitialVersion != nil && req.InitialVersion.Meta != nil {
				if _, present := req.InitialVersion.Meta[agentmemory.MetaKey]; !present {
					req.InitialVersion.Meta[agentmemory.MetaKey] = agentmemory.DefaultNew.Block()
				}
				// ADR-0050 amendment 3, decision 3: "Use project skills" is on
				// for a new agent's first draft, and off for every version
				// saved before, which has no key.
				projectskills.DefaultNew(req.InitialVersion.Meta)
			}
			if !applySoul(w, vBody, req.InitialVersion) {
				return
			}
			if !applyAvatarPack(w, vBody, projectID, req.InitialVersion, storedAvatarPacks{}) {
				return
			}
			initialVariables, _ = vBody["variables"].([]any)
			initialTags, _ = vBody["tags"].([]any)
		}
	}

	app, err := h.repo.Create(r.Context(), req)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	// #307, create half — versionFromBody folds `variables` into `meta`, and
	// that is all the create paths did, so an agent created WITH variables
	// answered 201 with them echoed back (the echo is built from `meta`) and
	// then read back empty forever: the READ path (fetchVersionDetails, which
	// serves the editor's own reload) SELECTs `application_variables` and
	// ignores `meta`. The rows must be written after repo.Create, not before —
	// application_variables.application_version_id REFERENCES
	// application_versions(id) (migrations/001_initial.sql), so the version row
	// has to exist first, and the repository owns that insert in its own
	// transaction which this handler cannot join.
	//
	// That ordering means the variable write can fail with a version already
	// committed. The application is deleted rather than returning a 500 over a
	// surviving half-created agent: the same rule the InitialVersion comment
	// above states for a missing version row, and the FK's ON DELETE CASCADE
	// takes any rows that did land with it. A create the caller was told
	// failed must leave nothing behind for them to find in the list.
	rollback := func(cause error) {
		if delErr := h.repo.Delete(r.Context(), projectID, app.ID); delErr != nil {
			// Nothing left to do for the caller — they get the failure
			// either way — but a stranded agent is worth a trail.
			slog.ErrorContext(r.Context(), "rollback of a half-created application failed",
				"application_id", app.ID, "err", delErr)
		}
		apierr.Write(w, cause)
	}
	if len(initialVariables) > 0 && len(app.Versions) > 0 {
		if err := h.replaceVersionVariables(r.Context(), projectID, app.Versions[0].ID, initialVariables); err != nil {
			rollback(err)
			return
		}
	}

	// The tags the create body carried, written to the same association table
	// a SAVE writes to.
	//
	// This path used to read every other key of the version body and not this
	// one, so the create-agent form's tag control was accepted with a 201 and
	// dropped: the same payload persisted its tags through
	// `PUT /version/...` and lost them through `POST /applications/...`. The
	// user who tagged an agent while creating it had to open it again and tag
	// it a second time, and nothing said so.
	//
	// It runs AFTER repo.Create for the reason the variables above do — the
	// association references application_versions(id), so the version row has
	// to exist — and it takes the same rollback: a create the caller was told
	// failed must leave no agent behind.
	if len(initialTags) > 0 && len(app.Versions) > 0 {
		if err := h.replaceVersionTags(r.Context(), projectID, app.Versions[0].ID, initialTags); err != nil {
			rollback(err)
			return
		}
	}

	resp := map[string]any{
		"id":          app.ID,
		"name":        app.Name,
		"description": app.Description,
		"type":        app.Type,
		"icon":        app.Icon,
		// The owning PROJECT, as Get and Update answer it (#533). The create
		// response used to echo the caller, so one route said "user" and the
		// next said "project" for one field of one entity.
		"owner_id":   projectID,
		"created_at": app.CreatedAt,
	}
	if len(app.Versions) > 0 {
		// The echo reports the tags the DATABASE holds after the write, the
		// same way the save's echo does: a duplicate name collapses to one
		// row and a blank name is dropped, so echoing the request would
		// over-report. It answered a hardcoded "none" while the create wrote
		// no association at all.
		s, _ := tenantSchema(projectID)
		versionDetails := versionDetailsResponse(app.Versions[0], user, userID,
			h.versionTagsOrEmpty(r.Context(), s, app.Versions[0].ID))
		versionDetails["discovery_weak_description"] = chatdiscovery.WeakDescription(app.Name, app.Description)
		resp["version_details"] = versionDetails
		resp["versions"] = []any{versionDetails}
	}
	writeJSON(w, http.StatusCreated, resp)
}

// versionFromBody maps a legacy-shaped version write body onto the columns
// application_versions actually has. `variables` has no column of its own on
// the version row — the legacy runtime carries it inside meta alongside
// step_limit — so it is folded into meta here, matching what the prototype's
// raw SQL did.
func versionFromBody(vBody map[string]any, authorID objectids.UserID) *applications.Version {
	name, _ := vBody["name"].(string)
	agentType, _ := vBody["agent_type"].(string)
	instructions, _ := vBody["instructions"].(string)
	welcomeMessage, _ := vBody["welcome_message"].(string)
	llmSettings, _ := vBody["llm_settings"].(map[string]any)
	starters := stringConversationStarters(vBody["conversation_starters"])
	pipelineSettings, _ := vBody["pipeline_settings"].(map[string]any)

	meta, _ := vBody["meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	if _, ok := meta["step_limit"]; !ok {
		meta["step_limit"] = defaultStepLimit
	}
	// #3751 — a deployment without the Code sandbox stores no switch for it.
	internaltools.DropUnavailable(meta)
	// Auto-discovery is written by its own route only (ADR-0080).
	discoveryoff.Drop(meta)
	if vars, ok := vBody["variables"].([]any); ok && len(vars) > 0 {
		meta["variables"] = vars
	}
	// #898 — the editor's Notes field, folded into `meta` the way the legacy
	// create path does (utils/create_utils.py:55-59). It runs AFTER the `meta`
	// assignment above so a body carrying both keys cannot have its notes
	// overwritten by its own stale `meta` copy — the legacy write path states
	// the same ordering rule (utils/application_utils.py:193-195).
	if notes, ok := vBody[notesMetaKey].(string); ok {
		meta[notesMetaKey] = notes
	}

	return &applications.Version{
		Name:                 name,
		AuthorID:             authorID,
		AgentType:            agentType,
		Instructions:         instructions,
		WelcomeMessage:       welcomeMessage,
		LLMSettings:          llmSettings,
		ConversationStarters: starters,
		Meta:                 meta,
		PipelineSettings:     pipelineSettings,
	}
}

const defaultStepLimit = 25

// notesMaxLength is the legacy ceiling on the field
// (legacy/plugins/elitea_core/models/pd/version.py:116,
// `notes: Optional[str] = Field(default=None, max_length=1000)`), which the
// editor's input also caps at. Enforced here so an API caller cannot store
// what the editor can never show back.
const notesMaxLength = 1000

// notesMetaKey is where the field LIVES.
//
// #898 — the editor's Notes control was written and then never mounted,
// because `version_details.notes` "has no column on application_versions".
// Neither does it in the legacy runtime: elitea_issues #5410 chose the `meta`
// jsonb over a dedicated column precisely to avoid a per-tenant schema
// migration, and the legacy write path folds the top-level field into
// `meta['notes']`
// (legacy/plugins/elitea_core/utils/application_utils.py:191-211,
// utils/create_utils.py:55-59) while its read path lifts it back out
// (models/pd/version.py:297-307, `hydrate_notes_from_meta`). This port does the
// same, so the two stores agree and no migration is needed.
const notesMetaKey = "notes"

// notesFromMeta answers the top-level `notes` value a version detail carries.
//
// The legacy runtime ALSO deletes the key from the `meta` copy it serves
// (legacy/plugins/elitea_core/models/pd/version.py:299-306), so that the
// predict payload and the indexer — both of which copy `meta` wholesale —
// never carry author-only documentation. This port deliberately leaves the key
// in place and answers it in both positions: `meta` is the store the agent
// editor round-trips (it spreads the object it read back into every save), so
// removing the key here would make an ordinary save of any OTHER field erase
// the notes. The legacy runtime has no such problem because its editor binds
// the top-level field. Nothing in this service forwards `meta` into a model
// turn, so the reason for the legacy deletion does not arise here.
func notesFromMeta(meta any) string {
	asMap, ok := meta.(map[string]any)
	if !ok {
		return ""
	}
	notes, _ := asMap[notesMetaKey].(string)
	return notes
}

// validateNotes refuses a `notes` value the store cannot hold. A body with no
// `notes` key at all is not an error — the field is optional everywhere.
func validateNotes(body map[string]any) (string, bool, error) {
	raw, present := body[notesMetaKey]
	if !present || raw == nil {
		return "", false, nil
	}
	notes, isString := raw.(string)
	if !isString {
		return "", false, apierr.BadRequest("notes must be a string")
	}
	if len([]rune(notes)) > notesMaxLength {
		return "", false, apierr.BadRequest(fmt.Sprintf("notes must be at most %d characters", notesMaxLength))
	}
	return notes, true, nil
}

// stringConversationStarters keeps only the STRING entries of a request
// body's `conversation_starters` array (elitea_issues #4933): the field is a
// loosely-typed jsonb passthrough (see `ConversationStarters` in
// api/openapi/v2.yaml), so an API caller could send `null`/a number/an
// object alongside real strings and have it persist verbatim — which then
// crashed the agent-hub starter panel (#4932) for anyone who opened that
// agent. `nil` is preserved when the key is absent/not an array at all (vs.
// an explicit `[]`), matching the prior type-assertion's semantics: callers
// downstream (`applications.go`'s conditional `ConversationStarters != nil`
// update) distinguish "field omitted" from "field explicitly emptied".
//
// It is no longer reachable from the create/update handlers below — #896
// replaced the silent filter with an upfront 400 (validateConversationStarters)
// so a malformed entry never overwrites previously-good data — but it stays
// exported to this file for any other caller that still wants the
// best-effort filter.
func stringConversationStarters(raw any) []any {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]any, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// validateConversationStarters rejects a `conversation_starters` array that
// carries any non-string entry (#896/ELITEA-0090/ELITEA-0093). The field is
// absent from the request or explicitly not an array (nil, so a caller can
// still omit it) is not this function's concern — only a present array with
// a bad element is. Returns nil when raw is absent/not an array/all-string.
func validateConversationStarters(raw any) error {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	for i, item := range items {
		if _, ok := item.(string); !ok {
			return apierr.BadRequest(fmt.Sprintf(
				"conversation_starters[%d] must be a string", i))
		}
	}
	return nil
}

// versionDetailsResponse builds the write echo. `tags` is the version's
// STORED tag list, read back by the caller after its own write — #345: the
// echo used to answer a hardcoded empty list, so a save that persisted tags
// still reported none and the editor blanked the control it had just sent.
// Pass nil from a path that writes no tags; the echo then says "none", which
// is what those paths really store.
func versionDetailsResponse(ver applications.Version, user auth.User, userID string, tags []map[string]any) map[string]any {
	if tags == nil {
		tags = []map[string]any{}
	}
	llm := ver.LLMSettings
	if llm == nil {
		llm = map[string]any{}
	}
	starters := ver.ConversationStarters
	if starters == nil {
		starters = []any{}
	}
	pipelineSettings := ver.PipelineSettings
	if pipelineSettings == nil {
		pipelineSettings = map[string]any{}
	}
	variables, _ := ver.Meta["variables"].([]any)
	if variables == nil {
		variables = []any{}
	}
	// #898 — the write echo answers `notes` the way the read does, so the
	// editor's own save response and its reload agree on where the field is.
	notes := notesFromMeta(any(ver.Meta))
	return map[string]any{
		"id":                    ver.ID,
		"application_id":        ver.ApplicationID,
		"name":                  ver.Name,
		"status":                ver.Status,
		"author_id":             userID,
		"created_at":            ver.CreatedAt,
		"author":                map[string]any{"id": userID, "email": user.Email, "name": user.Name},
		"meta":                  ver.Meta,
		"discovery_off":         discoveryoff.Off(ver.Meta),
		"notes":                 notes,
		"is_forked":             false,
		"is_default":            ver.IsDefault,
		"agent_type":            ver.AgentType,
		"instructions":          ver.Instructions,
		"welcome_message":       ver.WelcomeMessage,
		"soul":                  soulObject(ver.Soul),
		"avatar_pack":           soulObject(ver.AvatarPack),
		"llm_settings":          llm,
		"conversation_starters": starters,
		"pipeline_settings":     pipelineSettings,
		"tools":                 []any{},
		"variables":             variables,
		"tags":                  tags,
	}
}

func strVal(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	applicationID := chi.URLParam(r, "applicationID")
	user, ownerID, ok := principal(r)
	if !ok {
		apierr.Write(w, apierr.Unauthorized("an authenticated principal is required"))
		return
	}
	userID := ownerID.String()
	if refuseMalformedIDs(w, applicationID, "") {
		return
	}

	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}

	// Handle version update if present
	var versionData map[string]any
	if v, ok := body["version"].(map[string]any); ok {
		versionData = v
	}
	if err := entitylimits.CheckBody(body); err != nil {
		apierr.Write(w, err)
		return
	}
	if versionData != nil {
		if name, ok := versionData["name"].(string); ok {
			if err := entitylimits.CheckName("version.name", name); err != nil {
				apierr.Write(w, err)
				return
			}
		}
	}

	// Validate version IDs if provided
	if versionData != nil {
		// The application is the one in the path; the version is named here.
		versionID := anyStr(versionData, "id")

		// version id is required
		if _, hasID := versionData["id"]; !hasID {
			apierr.Write(w, apierr.BadRequest("version id is required"))
			return
		}

		// Validate version_id exists for this application
		versions, _ := h.repo.ListVersions(r.Context(), projectID, applicationID)
		found := false
		for _, ver := range versions {
			if ver.ID == versionID {
				found = true
				break
			}
		}
		if !found {
			apierr.Write(w, apierr.BadRequest("version id mismatch: not found for this application"))
			return
		}

		// Reject renaming protected versions (base, latest)
		if vName := anyStr(versionData, "name"); vName != "" {
			for _, ver := range versions {
				if ver.ID == versionID {
					if (ver.Name == "latest" || ver.Name == "base") && vName != ver.Name {
						apierr.Write(w, apierr.BadRequest("cannot rename base/latest version"))
						return
					}
				}
			}
		}
	}

	// Update application fields
	var req applications.UpdateRequest
	req.ProjectID = projectID
	req.ApplicationID = applicationID
	if n, ok := body["name"].(string); ok {
		req.Name = &n
	}
	if d, ok := body["description"].(string); ok {
		req.Description = &d
	}
	if ic, ok := body["icon"].(string); ok {
		req.Icon = &ic
	}

	// The version write shares the application write's transaction, so a
	// refused or failed version answers its own status and leaves the
	// application unchanged.
	var app applications.Application
	var ver applications.Version
	var err error
	versionID := ""
	if versionData != nil {
		versionID = anyStr(versionData, "id")
	}
	if versionID != "" {
		v := applications.Version{
			Name:     anyStr(versionData, "name"),
			EditorID: ownerID,
		}
		v.Present.Name = v.Name != ""
		// Same presence rule as UpdateVersion's own decode (#824): the
		// nested `version` stub can clear the instructions too.
		if instr, ok := versionData["instructions"].(string); ok {
			v.Instructions = instr
			v.Present.Instructions = true
		}
		app, ver, err = h.repo.UpdateWithVersion(r.Context(), req, versionID, v)
	} else {
		app, err = h.repo.Update(r.Context(), req)
	}
	if err != nil {
		apierr.Write(w, err)
		return
	}

	resp := map[string]any{
		"id":          app.ID,
		"name":        app.Name,
		"description": app.Description,
		"icon":        app.Icon,
		// The application's owner is the row's owner_id, not whoever is
		// editing it now — an update does not transfer ownership.
		"owner_id":   app.OwnerID,
		"created_at": app.CreatedAt,
	}
	if versionID != "" {
		// This branch writes name/instructions only, but the echo still
		// reports the version's real tags: they are stored state, not
		// something this request cleared (#345).
		s, _ := tenantSchema(projectID)
		details := versionDetailsResponse(ver, user, userID, h.versionTagsOrEmpty(r.Context(), s, versionID))
		h.addWeakDescription(r.Context(), s, applicationID, details)
		resp["version_details"] = details
	}

	writeJSON(w, http.StatusCreated, resp)
}

func anyStr(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	if v, ok := m[key].(float64); ok {
		return strconv.FormatInt(int64(v), 10)
	}
	return ""
}

func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	applicationID := chi.URLParam(r, "applicationID")
	if _, known := objectids.Param[objectids.ApplicationID](applicationID); !known {
		// An id that is not a GUID names no agent, and a delete of no agent is
		// answered like any other: nothing to remove.
		w.WriteHeader(http.StatusNoContent)
		return
	}

	s, ok := tenantSchema(projectID)
	if !ok {
		apierr.Write(w, apierr.NotFound("project not found"))
		return
	}

	// Guard: a published agent is unpublished first, and an embedded sub-agent
	// copy goes with the agent that holds it. A copy NO other agent holds any
	// more (its parent was deleted before the delete took copies along) is an
	// ordinary agent: refusing it left an agent in the list nothing could
	// remove.
	if h.pool != nil {
		var published, heldCopy bool
		if err := h.pool.QueryRow(r.Context(), fmt.Sprintf(`
SELECT
    EXISTS (SELECT 1 FROM %[1]s.application_versions WHERE application_id = $1 AND status = 'published'),
    EXISTS (
        SELECT 1
        FROM %[1]s.application_versions AS copy
        JOIN %[1]s.elitea_tools AS tool
          ON tool.type = 'application' AND tool.settings->>'application_id' = copy.application_id::text
        JOIN %[1]s.entity_tool_mapping AS mapping ON mapping.tool_id = tool.id AND mapping.entity_type = 'agent'
        JOIN %[1]s.application_versions AS holder ON holder.id = mapping.entity_version_id
        WHERE copy.application_id = $1 AND copy.status = 'embedded' AND holder.application_id <> $1)`, s),
			applicationID).Scan(&published, &heldCopy); err != nil {
			apierr.Write(w, apierr.Internal("failed to check published versions"))
			return
		}
		if published {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "Unpublish first. Cannot delete application with published versions.",
			})
			return
		}
		if heldCopy {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "This agent is the sub-agent copy of another agent. Delete or unpublish that agent, and this copy goes with it.",
			})
			return
		}
	}

	if err := h.repo.Delete(r.Context(), projectID, applicationID); err != nil {
		// Idempotent delete: return 204 even if not found
		if strings.Contains(err.Error(), "not found") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		apierr.Write(w, err)
		return
	}

	// Detach the deleted agent from every parent that used it as a sub-agent.
	if h.pool != nil {
		h.detachSubAgentReferences(r.Context(), s, applicationID)
		h.recordMarketplaceDismissal(r.Context(), projectID, applicationID)
	}

	w.WriteHeader(http.StatusNoContent)
}

// recordMarketplaceDismissal tells the Marketplace that a hired agent left its
// project, so the active hires and the dismissal rate of its listing stay true
// (ADR-0051 decision 5). It changes nothing for an agent that was not hired. A
// failure is logged: the delete has already happened and the next daily signals
// pass is not wrong enough to undo it.
func (h *Handler) recordMarketplaceDismissal(ctx context.Context, projectID, applicationID string) {
	project, projectOK := objectids.Param[objectids.ProjectID](projectID)
	application, applicationOK := objectids.Param[objectids.ApplicationID](applicationID)
	if !projectOK || !applicationOK {
		return
	}
	var by objectids.UserID
	if user, ok := auth.UserFromContext(ctx); ok {
		by, _ = objectids.ParseUserID(user.ID)
	}
	if err := marketplace.MarkDismissed(ctx, h.pool, project, marketplace.KindAgent, objectids.ObjectID(application), by); err != nil {
		slog.WarnContext(ctx, "marketplace: could not record the dismissal of a deleted agent",
			"project_id", project, "application_id", application, "error", err)
	}
}

// detachSubAgentReferences removes every sub-agent reference that points at a
// deleted application, so no parent version goes on offering a tool whose agent
// is gone.
//
// It used to be one statement against `%s.application_tools`, discarded with
// `_, _ =`. No migration in this repository creates that table — it exists only
// in legacy-migrated tenants — so on every schema this service builds the
// statement failed with 42P01 and the discard hid it. Nothing was ever
// detached: the parent's version kept listing the child, the chat resolver kept
// reading the row, and the only way to notice was to open the parent and find a
// tool whose agent no longer existed.
//
// The canonical pair is the same one internal/api/v2/eliteacore/application_relation.go
// writes and reads: an `elitea_tools` row of type `application` carrying the
// child pair in `settings`, plus an `entity_tool_mapping` row binding it to the
// parent version. The mapping goes first and the tool row goes only when
// nothing references it any more — publish CLONES mappings onto the published
// version reusing the same tool_id, so deleting the tool row first would strip
// the child from rows this delete was never asked to touch.
//
// Failures are logged rather than returned: the agent itself is already gone,
// and re-reporting the delete as a failure would tell the caller to retry a
// deletion that has happened.
func (h *Handler) detachSubAgentReferences(ctx context.Context, schema, applicationID string) {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		DELETE FROM %s.entity_tool_mapping AS mapping
		USING %s.elitea_tools AS tool
		WHERE mapping.tool_id = tool.id
		  AND tool.type = 'application'
		  AND tool.settings->>'application_id' = $1
		RETURNING mapping.tool_id`, schema, schema), applicationID)
	if err != nil {
		slog.ErrorContext(ctx, "delete agent: sub-agent detach failed",
			"schema", schema, "application_id", applicationID, "error", err)
		return
	}
	toolIDs := []objectids.ToolkitID{}
	for rows.Next() {
		var toolID objectids.ToolkitID
		if err := rows.Scan(&toolID); err != nil {
			rows.Close()
			slog.ErrorContext(ctx, "delete agent: sub-agent detach read failed",
				"schema", schema, "application_id", applicationID, "error", err)
			return
		}
		toolIDs = append(toolIDs, toolID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		slog.ErrorContext(ctx, "delete agent: sub-agent detach read failed",
			"schema", schema, "application_id", applicationID, "error", err)
		return
	}
	if len(toolIDs) > 0 {
		// A second statement, not a data-modifying CTE: the outer query of a
		// CTE reads the pre-delete snapshot, so it would still see the mappings
		// removed above and never collect the now-orphaned tool rows.
		if _, err := h.pool.Exec(ctx, fmt.Sprintf(`
			DELETE FROM %s.elitea_tools AS tool
			WHERE tool.id = ANY($1)
			  AND NOT EXISTS (
				SELECT 1 FROM %s.entity_tool_mapping AS other
				WHERE other.tool_id = tool.id)`, schema, schema), toolIDs); err != nil {
			slog.ErrorContext(ctx, "delete agent: orphaned sub-agent tool rows survived",
				"schema", schema, "application_id", applicationID, "error", err)
		}
	}

	// The legacy leg, probe-guarded exactly as the repository's own delete is
	// (internal/infra/db/repos/applications.go): a legacy-migrated tenant can
	// hold the same reference in `application_tools`, and leaving it there
	// resurrects the relation through the union read.
	var legacyTable *string
	if err := h.pool.QueryRow(ctx, `SELECT to_regclass($1)::text`,
		schema+".application_tools").Scan(&legacyTable); err != nil || legacyTable == nil {
		return
	}
	if _, err := h.pool.Exec(ctx, fmt.Sprintf(`
		DELETE FROM %s.application_tools
		WHERE type = 'application'
		  AND settings->>'application_id' = $1`, schema), applicationID); err != nil {
		slog.ErrorContext(ctx, "delete agent: legacy sub-agent detach failed",
			"schema", schema, "application_id", applicationID, "error", err)
	}
}

func (h *Handler) ListVersions(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	applicationID := chi.URLParam(r, "applicationID")
	if refuseMalformedIDs(w, applicationID, "") {
		return
	}

	versions, err := h.repo.ListVersions(r.Context(), projectID, applicationID)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"items": versions})
}

func (h *Handler) GetVersion(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	applicationID := chi.URLParam(r, "applicationID")
	versionID := chi.URLParam(r, "versionID")
	if refuseMalformedIDs(w, applicationID, versionID) {
		return
	}

	resp, err := h.fetchVersionDetails(r.Context(), projectID, applicationID, versionID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if resp == nil {
		apierr.Write(w, apierr.NotFound("version not found"))
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) CreateVersion(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	applicationID := chi.URLParam(r, "applicationID")
	if refuseMalformedIDs(w, applicationID, "") {
		return
	}

	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}

	// An agent installed from the Marketplace keeps the one version its snapshot
	// made: a new version would let its definition drift (ADR-0051 decision 3).
	if h.pool != nil {
		if schema, schemaOK := tenantSchema(projectID); schemaOK && marketplace.IsInstalledApplication(r.Context(), h.pool, schema, applicationID) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": marketplace.ReadOnlyCode, "msg": marketplace.ReadOnlyMessage})
			return
		}
	}

	name, _ := body["name"].(string)
	if name == "" {
		apierr.Write(w, apierr.BadRequest("version name is required"))
		return
	}
	if err := entitylimits.CheckName("name", name); err != nil {
		apierr.Write(w, err)
		return
	}

	user, ownerID, ok := principal(r)
	if !ok {
		apierr.Write(w, apierr.Unauthorized("an authenticated principal is required"))
		return
	}
	userID := ownerID.String()

	if value, _ := body["agent_type"].(string); value != "" {
		if _, accepted := agenttype.Normalize(value); accepted {
			_ = checkAgentType(w, body, "") // normalizes `agent` to `openai`
		} else {
			stored := ""
			if h.applicationHasAgentType(r.Context(), projectID, applicationID, value) {
				stored = value
			}
			if !checkAgentType(w, body, stored) {
				return
			}
		}
	}

	// #898 — the same ceiling the save path applies, on a new version.
	if _, _, notesErr := validateNotes(body); notesErr != nil {
		apierr.Write(w, notesErr)
		return
	}
	if !h.checkRunCaps(w, r, projectID, applicationID, body) || !h.checkMemoryAuto(w, r, projectID, applicationID, body) {
		return
	}
	if !checkOutputContracts(w, body, bodyAgentType(body, h.storedApplicationAgentType(r.Context(), projectID, applicationID, body))) ||
		!checkProjectSkillsSetting(w, body) {
		return
	}

	if llm, _ := body["llm_settings"].(map[string]any); !h.checkReasoningSetting(w, r, projectID, llm, false) {
		return
	}
	input := versionFromBody(body, ownerID)
	if !applySoul(w, body, input) {
		return
	}
	if !applyAvatarPack(w, body, projectID, input, h.avatarPacksForCreate(r.Context(), projectID, applicationID)) {
		return
	}
	input.CopySkillsFromVersionID = optionalSkillSourceVersionID[objectids.SkillVersionID](body["copy_skills_from_version_id"])
	input.CopyToolsFromVersionID = optionalSkillSourceVersionID[objectids.ApplicationVersionID](body["copy_tools_from_version_id"])
	previousProjectSkills := h.latestProjectSkills(r.Context(), projectID, applicationID)
	// A new version is as findable as the version it is made from (ADR-0080).
	h.inheritDiscovery(r.Context(), projectID, applicationID, input)
	ver, err := h.repo.CreateVersion(r.Context(), projectID, applicationID, *input)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	// A new version whose "Use project skills" differs from the version it
	// was made from (the application's latest before it; off for none) is a
	// change (ADR-0050 amendment 3, decision 8). A copy that keeps the value
	// is not.
	if on, stated := statedProjectSkills(body); stated && on != previousProjectSkills {
		h.recordProjectSkillsChange(r.Context(), ownerID, projectID, ver.ID, on)
	}

	// #307, the other create entry point ("save as a new version"). Same fold,
	// same gap, same ordering constraint as Create: the version row has to
	// exist before anything can reference it, so the rows go in afterwards and
	// a failure is undone by deleting the version that was just made. Unlike
	// Create there is no application to remove — the application predates this
	// request and keeps its other versions.
	//
	// Note this handler does NOT validate the project id itself; it relies on
	// replaceVersionVariables' own tenantSchema check, which is why that helper
	// returns a BadRequest rather than assuming a caller already screened it.
	if variables, _ := body["variables"].([]any); len(variables) > 0 {
		if err := h.replaceVersionVariables(r.Context(), projectID, ver.ID, variables); err != nil {
			if delErr := h.repo.DeleteVersion(r.Context(), projectID, applicationID, ver.ID); delErr != nil {
				slog.ErrorContext(r.Context(), "rollback of a half-created version failed",
					"application_id", applicationID, "version_id", ver.ID, "err", delErr)
			}
			apierr.Write(w, err)
			return
		}
	}
	var storedTags []map[string]any
	if tags, present := body["tags"].([]any); present {
		if err := h.replaceVersionTags(r.Context(), projectID, ver.ID, tags); err != nil {
			if delErr := h.repo.DeleteVersion(r.Context(), projectID, applicationID, ver.ID); delErr != nil {
				slog.ErrorContext(r.Context(), "rollback of a half-created tagged version failed",
					"application_id", applicationID, "version_id", ver.ID, "err", delErr)
			}
			apierr.Write(w, err)
			return
		}
		s, _ := tenantSchema(projectID)
		storedTags = h.versionTagsOrEmpty(r.Context(), s, ver.ID)
	}
	details := versionDetailsResponse(ver, user, userID, storedTags)
	if s, known := tenantSchema(projectID); known {
		h.addWeakDescription(r.Context(), s, applicationID, details)
	}
	writeJSON(w, http.StatusCreated, details)
}

// sha256Hex is a hex SHA-256: the digest of a precondition.
var sha256Hex = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

func (h *Handler) UpdateVersion(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	applicationID := chi.URLParam(r, "applicationID")
	versionID := chi.URLParam(r, "versionID")
	if refuseMalformedIDs(w, applicationID, versionID) {
		return
	}

	if _, ok := tenantSchema(projectID); !ok {
		apierr.Write(w, apierr.NotFound("project not found"))
		return
	}

	// Guard: block update of published/embedded versions. The stored
	// agent_type also decides whether meta may hold an output contract.
	var storedAgentType string
	// "Use project skills" as stored, so a save that changes it is audited.
	var storedProjectSkills, storedProjectSkillsKnown bool
	if h.pool != nil {
		s, _ := tenantSchema(projectID)
		var status string
		err := h.pool.QueryRow(r.Context(), fmt.Sprintf(
			`SELECT status, agent_type, COALESCE(meta -> $3 = 'true'::jsonb, false)
			   FROM %s.application_versions WHERE application_id = $1 AND id = $2`, s),
			applicationID, versionID, projectskills.MetaKey).Scan(&status, &storedAgentType, &storedProjectSkills)
		storedProjectSkillsKnown = err == nil
		if err == nil && (status == "published" || status == "embedded") {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "Published version can not be updated. Unpublish first.",
			})
			return
		}
	}

	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}

	// The definition of an agent installed from the Marketplace is read-only
	// (ADR-0051 decision 3). A save that repeats the stored values, as the editor
	// sends, is not a change.
	if h.pool != nil {
		if schema, schemaOK := tenantSchema(projectID); schemaOK &&
			marketplace.IsInstalledVersion(r.Context(), h.pool, schema, versionID) &&
			marketplace.DefinitionChanged(r.Context(), h.pool, schema, versionID, body) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": marketplace.ReadOnlyCode, "msg": marketplace.ReadOnlyMessage})
			return
		}
	}

	user, ownerID, ok := principal(r)
	if !ok {
		apierr.Write(w, apierr.Unauthorized("an authenticated principal is required"))
		return
	}

	// Only the keys the caller actually sent are written: the repository
	// leaves an unset field alone rather than blanking it. The previous
	// implementation opened its SET list with `updated_at = now()` —
	// application_versions has no updated_at column (migrations/001_initial
	// .sql), so every version update failed with 42P01 and returned a 500.
	//
	// #824 — presence is carried through to the repository, not folded into
	// emptiness here. The decode below always knew the difference (the `, ok`
	// on every type assertion IS the presence test), but it wrote the value
	// into a plain string, and the repository then read "" as "the caller
	// said nothing". So a client that cleared its welcome message got a 201
	// and read the old text back. `Present` keeps the two apart all the way
	// to the SET list.
	v := applications.Version{}
	if name, ok := body["name"].(string); ok {
		// `name` and `agent_type` are NOT NULL columns whose empty value the
		// platform cannot read back: the create path substitutes
		// defaultVersionName / defaultAgentType for "", and
		// _application_version_name_uc means a second blank-named version in
		// the same application would collide. So an explicit "" is REFUSED
		// here rather than written or — as before #824 — silently dropped.
		if name == "" {
			apierr.Write(w, apierr.BadRequest("name cannot be empty"))
			return
		}
		if err := entitylimits.CheckName("name", name); err != nil {
			apierr.Write(w, err)
			return
		}
		v.Name = name
		v.Present.Name = true
	}
	if instructions, ok := body["instructions"].(string); ok {
		v.Instructions = instructions
		v.Present.Instructions = true
	}
	if expected, ok := body["expected_instructions_sha256"]; ok {
		digest, isText := expected.(string)
		if !isText || !sha256Hex.MatchString(digest) {
			apierr.Write(w, apierr.BadRequest("expected_instructions_sha256 must be 64 hex characters"))
			return
		}
		v.ExpectedInstructionsSHA256 = strings.ToLower(digest)
	}
	if welcomeMessage, ok := body["welcome_message"].(string); ok {
		v.WelcomeMessage = welcomeMessage
		v.Present.WelcomeMessage = true
	}
	if !applySoul(w, body, &v) {
		return
	}
	if agentType, ok := body["agent_type"].(string); ok {
		if agentType == "" {
			apierr.Write(w, apierr.BadRequest("agent_type cannot be empty"))
			return
		}
		if !checkAgentType(w, body, storedAgentType) {
			return
		}
		agentType, _ = body["agent_type"].(string)
		v.AgentType = agentType
		v.Present.AgentType = true
	}
	if llm, ok := body["llm_settings"].(map[string]any); ok {
		if !h.checkReasoningSetting(w, r, projectID, llm, false) {
			return
		}
		v.LLMSettings = llm
	}
	if _, ok := body["conversation_starters"].([]any); ok {
		// #896/elitea_issues #4933 — a non-string entry is REFUSED outright
		// (400) rather than silently filtered: the filter used to let a
		// malformed update overwrite previously-valid starters with no
		// refusal, which is worse than the #4932 crash it was chasing.
		if err := validateConversationStarters(body["conversation_starters"]); err != nil {
			apierr.Write(w, err)
			return
		}
		v.ConversationStarters = stringConversationStarters(body["conversation_starters"])
	}
	// `meta` on a version save is a PATCH, not the whole column.
	//
	// The repository MERGES what arrives here into the stored object
	// (infra/db/repos/applications.go, UpdateVersion), and this branch is
	// half of the reason it has to. The other half is the `variables` fold
	// below, which builds a `meta` out of nothing when the body carries no
	// `meta` key at all.
	//
	// Neither one carries the keys it is not about. The agent editor sends
	// `{step_limit, internal_tools}`; the fold sends `{variables}`; the
	// stored column also holds `icon_meta` and the three fork-provenance
	// keys. While the repository replaced the column, an ordinary save
	// therefore destroyed every key the client did not happen to model —
	// `step_limit` included, which is one of the gates the Rust runtime
	// admits a stored agent on, so an agent could be edited into being
	// unrunnable by a request that answered 201.
	// ADR-0043 decision 2: an invalid output contract (meta or a pipeline
	// LLM node) is refused before anything is written.
	if !checkOutputContracts(w, body, bodyAgentType(body, storedAgentType)) || !checkProjectSkillsSetting(w, body) {
		return
	}
	if meta, ok := body["meta"].(map[string]any); ok {
		if !h.checkRunCaps(w, r, projectID, applicationID, body) || !h.checkMemoryAuto(w, r, projectID, applicationID, body) {
			return
		}
		// #3751 — as on create: no sandbox switch where there is no sandbox.
		internaltools.DropUnavailable(meta)
		// A general save keeps the stored Auto-discovery value: the meta is
		// merged key by key, so a key left out is a key kept (ADR-0080).
		discoveryoff.Drop(meta)
		v.Meta = meta
	}
	// #307 — `variables` had NO branch here at all, so the agent editor's
	// variables were accepted with a 201 and silently discarded on every
	// save; only CreateVersion persisted them, and only into `meta`.
	//
	// Presence-based, not `len(vars) > 0` as on the create path: on an
	// update, an empty array is a real, distinguishable user action
	// ("I deleted my last variable"), and dropping it would leave exactly
	// the silent no-op this branch exists to fix. A body with no
	// `variables` key at all still leaves the stored value alone.
	variables, hasVariables := body["variables"].([]any)
	// #345 — `tags` had no branch here either, and the two read paths
	// answered a hardcoded empty list, so a tag edit was accepted with a 201
	// and lost twice over. Presence-based for the same reason `variables`
	// above is: an empty array is a real user action ("I removed my last
	// tag") and must delete the association rows, while a body with no
	// `tags` key leaves the stored set alone.
	tags, hasTags := body["tags"].([]any)
	// The write-side fold `versionFromBody` performs (variables have no
	// column on application_versions), kept so this endpoint's own 201 echo
	// — built by `versionDetailsResponse`, which reads `meta["variables"]`
	// — reports what was actually saved. It must run AFTER the `meta`
	// assignment above or the client's stale `meta.variables` (which it
	// spreads from the stored blob) would win over the edit.
	//
	// When the body carries no `meta` key this builds a ONE-KEY object. It
	// is a patch and the repository merges it; it was a whole-column write,
	// which is how a save of the variables alone erased `step_limit`,
	// `icon_meta` and the fork provenance.
	if hasVariables {
		if v.Meta == nil {
			v.Meta = map[string]any{}
		}
		v.Meta["variables"] = variables
	}
	// #898 — `notes`, the same fold, on the save path this time. Presence-based:
	// a body with no `notes` key leaves the stored value alone, and an explicit
	// "" clears it (the patch merge cannot delete a key, and "" is what the
	// editor's emptied field sends). It runs after the `meta` branch above for
	// the ordering reason stated there.
	if notes, hasNotes, notesErr := validateNotes(body); notesErr != nil {
		apierr.Write(w, notesErr)
		return
	} else if hasNotes {
		if v.Meta == nil {
			v.Meta = map[string]any{}
		}
		v.Meta[notesMetaKey] = notes
	}
	// Pipeline flow-graph layout. Without this the pipeline editor's Save
	// returned 200 while silently discarding every node/edge edit (#135) —
	// the graph itself round-trips through `instructions` (the pipeline
	// YAML), this column carries the laid-out node/edge positions the
	// editor restores on reload.
	if pipelineSettings, ok := body["pipeline_settings"].(map[string]any); ok {
		v.PipelineSettings = pipelineSettings
	}
	// ADR-0050 decision 6: after the meta branches, because the pack's still
	// joins the meta patch as icon_meta.
	if !applyAvatarPack(w, body, projectID, &v, h.avatarPacksForUpdate(r.Context(), projectID, applicationID, versionID)) {
		return
	}

	// The saving user authors the revision this save appends (ADR-0040
	// decision 2).
	v.EditorID = ownerID
	ver, err := h.repo.UpdateVersion(r.Context(), projectID, applicationID, versionID, v)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	// The stored value is read before the write, outside its transaction: two
	// saves at once can each audit their own value, and the last write wins.
	// Without the read (no pool, or it failed) the save is audited when it
	// states the setting at all, so a change is never left out.
	if on, stated := statedProjectSkills(body); stated && (!storedProjectSkillsKnown || on != storedProjectSkills) {
		h.recordProjectSkillsChange(r.Context(), ownerID, projectID, versionID, on)
	}
	// #307, second half — the meta fold above is NOT enough on its own, and a
	// green "the row's meta now holds my variables" assertion hides why: the
	// two sides of the round trip read different stores. Every write path
	// puts variables in `meta`, but the READ path (`fetchVersionDetails`,
	// which serves GET /version/... and therefore the editor's own reload)
	// SELECTs them from the `application_variables` table and ignores `meta`
	// entirely. So a save whose only effect was on `meta` still came back
	// empty on reload — the same 200-that-lies shape the field already had.
	// This replaces the version's rows in that table, the legacy-shaped store
	// `eliteacore`'s own version-create path already writes
	// (eliteacore/handler.go:2485-2497).
	if hasVariables {
		if err := h.replaceVersionVariables(r.Context(), projectID, versionID, variables); err != nil {
			apierr.Write(w, err)
			return
		}
	}
	if hasTags {
		if err := h.replaceVersionTags(r.Context(), projectID, versionID, tags); err != nil {
			apierr.Write(w, err)
			return
		}
	}
	// The echo reports the tags the database holds AFTER the write, not the
	// list the caller sent: a duplicate name collapses to one row and a
	// blank name is dropped, so echoing the request would over-report.
	s, _ := tenantSchema(projectID)
	details := versionDetailsResponse(ver, user, ownerID.String(), h.versionTagsOrEmpty(r.Context(), s, versionID))
	h.addWeakDescription(r.Context(), s, applicationID, details)
	writeJSON(w, http.StatusCreated, details)
}

// versionTagsOrEmpty reads the version's tags in the shape the legacy
// TagListModel serializes — {id, name, data} — which is what the agent
// editor's tag control binds to
// (legacy/plugins/elitea_core/models/pd/version.py:73-74).
//
// It answers an empty list, never nil, so the JSON always carries `[]`
// rather than `null`. A nil pool (the repository-only unit wiring) answers
// an empty list too, matching every other pool-guarded read in this file. A
// query failure is logged and answered as "no tags": the caller is a
// response builder with no error channel, and a tag read must not turn a
// readable version into a 500.
func (h *Handler) versionTagsOrEmpty(ctx context.Context, schema, versionID string) []map[string]any {
	tags := make([]map[string]any, 0)
	if h.pool == nil || schema == "" {
		return tags
	}
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT t.id, t.name, COALESCE(t.data::text, 'null')
		FROM %s.application_version_tag_association a
		JOIN %s.tags t ON t.id = a.tag_id
		WHERE a.version_id = $1
		ORDER BY t.name`, schema, schema), versionID)
	if err != nil {
		slog.ErrorContext(ctx, "could not read the tags of a version",
			"schema", schema, "version_id", versionID, "err", err)
		return tags
	}
	defer rows.Close()
	for rows.Next() {
		var id objectids.ObjectID
		var name, dataText string
		if err := rows.Scan(&id, &name, &dataText); err != nil {
			slog.ErrorContext(ctx, "could not scan a tag of a version",
				"schema", schema, "version_id", versionID, "err", err)
			return tags
		}
		var data any
		// dataText is DB-stored JSON — cannot fail.
		_ = json.Unmarshal([]byte(dataText), &data)
		tags = append(tags, map[string]any{"id": id, "name": name, "data": data})
	}
	if err := rows.Err(); err != nil {
		slog.ErrorContext(ctx, "could not read every tag of a version",
			"schema", schema, "version_id", versionID, "err", err)
	}
	return tags
}

// tagNameFrom reads the name out of one entry of a `tags` write list.
//
// The wire shape is the object VersionTag declares ({id, name, data}), which
// is what the legacy PromptTagUpdateModel accepts and what the editor sends. A
// bare string is accepted as well, because the skills write path speaks that
// shape (repos/skills.go upsertBaseSkillVersion takes []string) and a client
// that reuses it must not have its tags silently dropped.
func tagNameFrom(raw any) (string, any) {
	if name, ok := raw.(string); ok {
		return strings.TrimSpace(name), nil
	}
	entry, _ := raw.(map[string]any)
	if entry == nil {
		return "", nil
	}
	name, _ := entry["name"].(string)
	return strings.TrimSpace(name), entry["data"]
}

// replaceVersionTags makes `application_version_tag_association` match the
// list the caller sent, exactly — deleting the associations they dropped,
// not only adding the ones they kept. It mirrors
// repos/skills.go's upsertBaseSkillVersion, which does the same job for a
// skill version, and the legacy `version.tags.clear()` then re-append
// (legacy/plugins/elitea_core/utils/application_utils.py:214-227).
//
// Transactional: a partial application would leave the version showing a
// mixture of the old and the new list with nothing reporting a failure. A
// nil pool is a no-op, matching replaceVersionVariables.
//
// Tags are keyed by name — `tags.name` is UNIQUE per tenant schema, so one
// name is one row shared by every version that carries it. An entry's `id`
// is therefore ignored, exactly as the legacy runtime ignores it. `data` is
// written only when the name is NEW: an existing tag keeps the data it already
// has, because it belongs to every other version using that name too.
func (h *Handler) replaceVersionTags(ctx context.Context, projectID, versionID string, tags []any) error {
	if h.pool == nil {
		return nil
	}
	s, ok := tenantSchema(projectID)
	if !ok {
		return apierr.BadRequest("invalid project id")
	}
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return apierr.Internal("could not save tags")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`DELETE FROM %s.application_version_tag_association WHERE version_id = $1`, s), versionID); err != nil {
		return apierr.Internal("could not save tags")
	}
	seen := make(map[string]bool, len(tags))
	for _, raw := range tags {
		name, data := tagNameFrom(raw)
		// A nameless tag cannot be stored (`tags.name` is NOT NULL) and the
		// editor emits one the moment a user opens the control, so it is
		// skipped rather than failing the whole save — the same rule
		// replaceVersionVariables applies to a nameless variable.
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true

		var dataJSON []byte
		if data != nil {
			encoded, err := json.Marshal(data)
			if err != nil {
				return apierr.BadRequest("invalid tag data")
			}
			dataJSON = encoded
		}
		var tagID objectids.ObjectID
		if err := tx.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.tags (name, data) VALUES ($1, $2::jsonb)
			ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
			RETURNING id`, s), name, dataJSON).Scan(&tagID); err != nil {
			return apierr.Internal("could not save tags")
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.application_version_tag_association (version_id, tag_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, s), versionID, tagID); err != nil {
			return apierr.Internal("could not save tags")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return apierr.Internal("could not save tags")
	}
	return nil
}

// replaceVersionVariables makes `application_variables` match the list the
// caller sent, exactly — deleting the rows they dropped, not only upserting
// the ones they kept. Transactional: a partial application would leave the
// version showing a mixture of the old and new lists with nothing reporting
// a failure. A nil pool (the unit-test/repo-only wiring) is a no-op, matching
// every other pool-guarded branch in this file.
func (h *Handler) replaceVersionVariables(ctx context.Context, projectID, versionID string, variables []any) error {
	if h.pool == nil {
		return nil
	}
	s, ok := tenantSchema(projectID)
	if !ok {
		return apierr.BadRequest("invalid project id")
	}
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return apierr.Internal("could not save variables")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`DELETE FROM %s.application_variables WHERE application_version_id = $1`, s), versionID); err != nil {
		return apierr.Internal("could not save variables")
	}
	for _, raw := range variables {
		entry, _ := raw.(map[string]any)
		if entry == nil {
			continue
		}
		name, _ := entry["name"].(string)
		if name == "" {
			// The table's own UNIQUE (application_version_id, name) makes a
			// nameless variable meaningless, and the editor emits a blank
			// row the moment a user clicks "add" — skipping it here is what
			// keeps that half-typed row from failing the whole save.
			continue
		}
		value, _ := entry["value"].(string)
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`INSERT INTO %s.application_variables (application_version_id, name, value, created_at) VALUES ($1, $2, $3, now() AT TIME ZONE 'UTC')
			 ON CONFLICT (application_version_id, name) DO UPDATE SET value = EXCLUDED.value`, s),
			versionID, name, value); err != nil {
			return apierr.Internal("could not save variables")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return apierr.Internal("could not save variables")
	}
	return nil
}

func (h *Handler) DeleteVersion(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	applicationID := chi.URLParam(r, "applicationID")
	versionID := chi.URLParam(r, "versionID")
	if refuseMalformedIDs(w, applicationID, versionID) {
		return
	}

	if _, ok := tenantSchema(projectID); !ok {
		apierr.Write(w, apierr.NotFound("project not found"))
		return
	}

	// The one version of an installed agent is its definition (ADR-0051).
	if h.pool != nil {
		if schema, schemaOK := tenantSchema(projectID); schemaOK && marketplace.IsInstalledVersion(r.Context(), h.pool, schema, versionID) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": marketplace.ReadOnlyCode, "msg": marketplace.ReadOnlyMessage})
			return
		}
	}

	// Guard: block deletion of published/embedded versions
	if h.pool != nil {
		s, _ := tenantSchema(projectID)
		var status string
		err := h.pool.QueryRow(r.Context(), fmt.Sprintf(
			`SELECT status FROM %s.application_versions WHERE application_id = $1 AND id = $2`, s),
			applicationID, versionID).Scan(&status)
		if err == nil && (status == "published" || status == "embedded") {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "Unpublish first. Cannot delete a published version.",
			})
			return
		}
	}

	// #894 — the "Replace & Delete" half of the version-in-use flow.
	//
	// `replacement_version_id` has been a documented query parameter of this
	// route since the spec was written, and the handler never read it: the
	// delete went through regardless, leaving every parent that referenced
	// this version as a sub-agent pointing at a row that no longer exists.
	// The legacy runtime refuses that delete outright and repoints the
	// references when a replacement is named
	// (`legacy/plugins/elitea_core/rpc/application.py:1869-1961`). Both
	// halves are here now.
	if h.pool != nil {
		s, _ := tenantSchema(projectID)
		replacementID := strings.TrimSpace(r.URL.Query().Get("replacement_version_id"))
		referenced, err := h.versionIsReferenced(r.Context(), s, versionID)
		if err != nil {
			apierr.Write(w, apierr.Internal("could not check whether the version is in use"))
			return
		}
		if referenced {
			if replacementID == "" {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"error": "Version is in use and no replacement version provided. " +
						"Use check_version_in_use first to get replacement options.",
				})
				return
			}
			if err := h.repointVersionReferences(r.Context(), s, applicationID, versionID, replacementID); err != nil {
				apierr.Write(w, err)
				return
			}
		}
	}

	if err := h.repo.DeleteVersion(r.Context(), projectID, applicationID, versionID); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// versionIsReferenced reports whether any OTHER version references this one as
// a sub-agent — a row of `elitea_tools` (type='application') naming it, bound
// to a parent version through `entity_tool_mapping`.
//
// The join is the rule, not a convenience: a tool row with no valid parent
// mapping is an ORPHAN, and the legacy runtime deletes those rather than
// demanding a replacement for them (rpc/application.py:1911-1930).
// `DeleteVersion` in the repository already removes this version's own mapping
// rows, so an orphan cannot outlive the delete either way.
func (h *Handler) versionIsReferenced(ctx context.Context, schema, versionID string) (bool, error) {
	var referenced bool
	err := h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT EXISTS (
			SELECT 1
			FROM %s.elitea_tools AS tool
			JOIN %s.entity_tool_mapping AS mapping ON mapping.tool_id = tool.id
			WHERE tool.type = 'application'
			  AND COALESCE(tool.settings->>'application_version_id', tool.settings->>'version_id') = $1
			  AND mapping.entity_version_id <> $1::uuid)`, schema, schema), versionID).Scan(&referenced)
	if err != nil {
		slog.ErrorContext(ctx, "delete version: in-use check failed",
			"schema", schema, "version_id", versionID, "err", err)
		return false, err
	}
	return referenced, nil
}

// repointVersionReferences moves every sub-agent reference to `versionID` onto
// `replacementID`, which must be another version of the SAME application.
//
// The stale `version_id` spelling is dropped rather than left beside the new
// key: readers COALESCE `application_version_id` first, so a row carrying both
// would resolve correctly today and disagree with itself forever after.
func (h *Handler) repointVersionReferences(ctx context.Context, schema, applicationID, versionID, replacementID string) error {
	if _, ok := objectids.Param[objectids.ApplicationVersionID](replacementID); !ok {
		return apierr.BadRequest("replacement_version_id must be a version id")
	}
	if replacementID == versionID {
		return apierr.BadRequest("the replacement version cannot be the version being deleted")
	}
	// One transaction: the parents are locked, walked with the replacement and
	// re-pointed, so no attach can change a parent between the check and the move.
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return apierr.Internal("could not move the references to the replacement version")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The version being replaced is locked first: an attach of it takes the row
	// FOR SHARE, so every reference to it is committed before the parents are
	// read, and none can be added until the move commits.
	var locked objectids.ApplicationVersionID
	if err := tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT id FROM %s.application_versions WHERE id = $1 AND application_id = $2 FOR UPDATE`, schema),
		versionID, applicationID).Scan(&locked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.NotFound("version not found")
		}
		return apierr.Internal("could not move the references to the replacement version")
	}
	var sameApplication bool
	if err := tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT EXISTS (SELECT 1 FROM %s.application_versions WHERE id = $1 AND application_id = $2)`, schema),
		replacementID, applicationID).Scan(&sameApplication); err != nil {
		slog.ErrorContext(ctx, "delete version: replacement lookup failed",
			"schema", schema, "replacement_version_id", replacementID, "err", err)
		return apierr.Internal("could not read the replacement version")
	}
	if !sameApplication {
		return apierr.BadRequest("the replacement version must belong to the same agent")
	}
	// FU-244: re-pointing is a version switch for every parent; each parent
	// must still hold with the replacement (no cycle, at most 3 agent levels).
	if err := checkRepointedParents(ctx, tx, schema, applicationID, versionID, replacementID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		UPDATE %s.elitea_tools AS tool
		SET settings = jsonb_set(tool.settings, '{application_version_id}', to_jsonb($1::text)) - 'version_id'
		WHERE tool.type = 'application'
		  AND COALESCE(tool.settings->>'application_version_id', tool.settings->>'version_id') = $2`, schema),
		replacementID, versionID); err != nil {
		slog.ErrorContext(ctx, "delete version: repoint failed",
			"schema", schema, "version_id", versionID, "replacement_version_id", replacementID, "err", err)
		return apierr.Internal("could not move the references to the replacement version")
	}
	if err := tx.Commit(ctx); err != nil {
		return apierr.Internal("could not move the references to the replacement version")
	}
	return nil
}

// checkRepointedParents walks every parent that references versionID as if it
// referenced replacementID (FU-244): re-pointing is a version switch for each of
// them. The substitution applies to the whole walk, so a parent reached through
// another parent sees the replacement too. The parents are locked first (the
// relation attach locks the same rows).
func checkRepointedParents(ctx context.Context, tx pgx.Tx, schema, applicationID, versionID, replacementID string) error {
	appID, appOK := objectids.Param[objectids.ApplicationID](applicationID)
	oldID, oldOK := objectids.Param[objectids.ApplicationVersionID](versionID)
	newID, newOK := objectids.Param[objectids.ApplicationVersionID](replacementID)
	if !appOK || !oldOK || !newOK {
		return apierr.BadRequest("replacement_version_id must be a version id")
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT version.application_id, version.id
		FROM %s.application_versions AS version
		WHERE version.id IN (
			SELECT mapping.entity_version_id
			FROM %s.elitea_tools AS tool
			JOIN %s.entity_tool_mapping AS mapping ON mapping.tool_id = tool.id
			WHERE tool.type = 'application'
			  AND COALESCE(tool.settings->>'application_version_id', tool.settings->>'version_id') = $1
			  AND mapping.entity_version_id <> $1::uuid)
		ORDER BY version.id
		FOR UPDATE OF version`, schema, schema, schema), versionID)
	if err != nil {
		return apierr.Internal("could not read the versions that use this one")
	}
	var parents []applicationcomposition.Identity
	for rows.Next() {
		var parent applicationcomposition.Identity
		if err := rows.Scan(&parent.ApplicationID, &parent.VersionID); err != nil {
			rows.Close()
			return apierr.Internal("could not read the versions that use this one")
		}
		parents = append(parents, parent)
	}
	rows.Close()
	if rows.Err() != nil {
		return apierr.Internal("could not read the versions that use this one")
	}
	source := repointedSource{
		inner: repos.NewCompositionSource(tx, schema),
		from:  applicationcomposition.Identity{ApplicationID: appID, VersionID: oldID},
		to:    applicationcomposition.Identity{ApplicationID: appID, VersionID: newID},
	}
	for _, parent := range parents {
		err := applicationcomposition.CheckWithAncestors(ctx, source, parent, nil)
		if refusal := applicationcomposition.Refusal(err); refusal != nil {
			return refusal
		}
		if err != nil {
			return apierr.Internal("could not check the versions that use this one")
		}
	}
	return nil
}

// repointedSource reads every version as it will be once the references to
// from point at to.
type repointedSource struct {
	inner    *repos.CompositionSource
	from, to applicationcomposition.Identity
}

func (s repointedSource) Version(ctx context.Context, id applicationcomposition.Identity) (applicationcomposition.Version, bool, error) {
	version, ok, err := s.inner.Version(ctx, id)
	for index := range version.Attachments {
		if version.Attachments[index].Identity == s.from {
			version.Attachments[index].Identity = s.to
		}
	}
	return version, ok, err
}

func (s repointedSource) Prefetch(ctx context.Context, ids []applicationcomposition.Identity) error {
	return s.inner.Prefetch(ctx, ids)
}

func (s repointedSource) Parents(ctx context.Context, ids []applicationcomposition.Identity) ([]applicationcomposition.Identity, error) {
	return s.inner.Parents(ctx, ids)
}

func (h *Handler) SetDefaultVersion(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	applicationID := chi.URLParam(r, "applicationID")

	// The path names the version. The route takes no body.
	versionID := chi.URLParam(r, "versionID")
	if refuseMalformedIDs(w, applicationID, versionID) {
		return
	}

	if err := h.repo.SetDefaultVersion(r.Context(), projectID, applicationID, versionID); err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) BatchReplaceVersion(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	oldVersionID := chi.URLParam(r, "oldVersionID")
	newVersionID := chi.URLParam(r, "newVersionID")
	deleteOld := r.URL.Query().Get("delete_old") == "true"
	if refuseMalformedIDs(w, "", oldVersionID) || refuseMalformedIDs(w, "", newVersionID) {
		return
	}

	if err := h.repo.BatchReplaceVersion(r.Context(), projectID, oldVersionID, newVersionID, deleteOld); err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// secretHeaderRefusal reports why the `X-SECRET` request header cannot pass the
// check the legacy `check_secret_header` makes, or nil when it passes.
//
// THE CHECK IS CLOSED. The legacy runtime reads
// `secrets.get("secrets_header_value", "secret")`
// (legacy/plugins/elitea_core/utils/secrets.py:4-9), so a project whose vault
// holds no value accepts the literal string "secret" — a value every reader of
// that source knows. This handler refuses such a project instead (#408 step 3).
//
// The refusal is safe now because the value always exists and always travels:
//   - provisioning seals a random value into every new project vault
//     (internal/application/projectprovisioning/steps.go, #408 step 1);
//   - the start-up backfill gives every older project one
//     (internal/api/v2/secrets/secrets_header_value.go, #408 step 2);
//   - the runtime hands the project's own value to the worker, which puts it on
//     every SDK call (internal/infra/storage/index_runtime_context.go and
//     services/elitea-worker-python/src/elitea_worker/agents/client_context.py).
//
// So a project with no value is a FAULT, not a state a caller may authenticate
// in, and the three causes answer differently on purpose:
//
//	no value in a readable vault   403 — provisioning or the backfill did not
//	                                     reach this project. Nothing can pass.
//	the vault will not open        403 — the same for the caller, and it is
//	                                     already the pre-#408 behaviour.
//	a value that does not match    400 — the legacy status and body, exactly.
//
// A caller here is already authenticated and already holds the
// `models.applications.version.details` project permission, so a message that
// names the missing secret discloses nothing the caller may not read, and it is
// the one message that names the repair.
func (h *Handler) secretHeaderRefusal(
	ctx context.Context,
	secretsReader secretsHeaderReader,
	projectID, received string,
) error {
	expected, err := secretsReader.ResolveSecretValue(ctx, projectID, currentSecretsHeaderName)
	switch {
	case err == nil && expected != "":
	case err == nil,
		errors.Is(err, secrets.ErrSecretNotFound),
		errors.Is(err, secrets.ErrVaultAbsent):
		// `err == nil` with an empty value is the same fault: a vault that
		// holds the key with no text would authenticate an empty header, and
		// an empty header is what a caller that sets none sends.
		slog.WarnContext(ctx,
			"the project has no X-SECRET value, so the version details route refuses every caller",
			"project_id", projectID,
			"secret", currentSecretsHeaderName)
		return apierr.Forbidden(
			"This project has no " + currentSecretsHeaderName + " secret. " +
				"The version details route cannot authenticate a caller until the project has one.")
	default:
		// A vault that exists and will not open. To treat it as "no secret set"
		// would make a broken vault an open door, so it refuses.
		slog.WarnContext(ctx,
			"the project vault will not open, so the version details route refuses every caller",
			"project_id", projectID)
		return apierr.Forbidden("This project vault cannot be read.")
	}
	// Constant-time comparison: the header is attacker-supplied and the vault
	// value is a shared credential.
	if subtle.ConstantTimeCompare([]byte(received), []byte(expected)) != 1 {
		// The exact legacy status and body for this failure.
		return apierr.BadRequest("Invalid secret header")
	}
	return nil
}

// secretsHeaderReader is the one vault operation the `X-SECRET` check makes.
//
// It is an interface because every branch above is decided by what this call
// returns. A test that must start PostgreSQL to reach those branches proves the
// wiring and not the rule, and the rule is the part that refuses.
type secretsHeaderReader interface {
	ResolveSecretValue(ctx context.Context, projectID, secretRef string) (string, error)
}

// currentSecretsHeaderName is the project-vault secret the legacy runtime
// compares the `X-SECRET` request header against.
const currentSecretsHeaderName = "secrets_header_value"

// GetVersionExpanded returns version details with expanded and unsecreted
// toolkit configurations.
//
// It serves the SDK's `get_app_version_details`
// (elitea_sdk/runtime/clients/client.py:681-688), which issues a body-less
// PATCH. The handler therefore never reads the request body: a PATCH on this
// path is a READ, not a partial update, and the legacy handler
// (legacy/plugins/elitea_core/api/v2/version.py:107-156) reads no body either.
//
// Authentication follows the legacy runtime: the `X-SECRET` header must equal
// the PROJECT vault's `secrets_header_value`. The retired implementation
// compared it to the `APPLICATION_SECRET_KEY` process environment variable —
// one value for every project, which no deployment sets — so the route could
// never have authenticated a real SDK caller.
func (h *Handler) GetVersionExpanded(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	applicationID := chi.URLParam(r, "applicationID")
	versionID := chi.URLParam(r, "versionID")

	if h.pool == nil {
		apierr.Write(w, apierr.Internal("database pool not available"))
		return
	}

	ctx := r.Context()
	s, ok := tenantSchema(projectID)
	if !ok {
		apierr.Write(w, apierr.NotFound("project not found"))
		return
	}

	secretsHandler := secrets.NewHandler(h.pool)
	if refusal := h.secretHeaderRefusal(ctx, secretsHandler, projectID, r.Header.Get("X-SECRET")); refusal != nil {
		apierr.Write(w, refusal)
		return
	}

	// A malformed id names no version: the answer of one nobody has, and only
	// after the caller proved the secret.
	if refuseMalformedIDs(w, applicationID, versionID) {
		return
	}
	var id objectids.ApplicationVersionID
	var appID objectids.ApplicationID
	var name, status, agentType string
	var instructions, welcomeMsg *string
	var llmSettingsJSON, metaJSON, startersJSON, pipelineSettingsJSON []byte
	var createdAt interface{}
	var authorID *objectids.UserID

	err := h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT v.id, v.application_id, v.name, v.status, v.created_at,
			v.agent_type, v.instructions, v.welcome_message,
			COALESCE(v.llm_settings::text, '{}'), COALESCE(v.meta::text, '{}'),
			COALESCE(v.conversation_starters::text, '[]'),
			COALESCE(v.pipeline_settings::text, '{}'),
			v.author_id
		FROM %s.application_versions v
		WHERE v.application_id = $1 AND v.id = $2`, s), applicationID, versionID).Scan(
		&id, &appID, &name, &status, &createdAt,
		&agentType, &instructions, &welcomeMsg,
		&llmSettingsJSON, &metaJSON, &startersJSON, &pipelineSettingsJSON,
		&authorID,
	)
	if err != nil {
		apierr.Write(w, apierr.NotFound("version not found"))
		return
	}

	var llmSettings, meta, starters, pipelineSettings any
	// JSON was read from DB via COALESCE — cannot be invalid JSON
	_ = json.Unmarshal(llmSettingsJSON, &llmSettings)
	_ = json.Unmarshal(metaJSON, &meta)
	_ = json.Unmarshal(startersJSON, &starters)
	_ = json.Unmarshal(pipelineSettingsJSON, &pipelineSettings)

	instrVal := ""
	if instructions != nil {
		instrVal = *instructions
	}
	welcomeVal := ""
	if welcomeMsg != nil {
		welcomeVal = *welcomeMsg
	}

	// The project every tool below belongs to.
	//
	// Read BEFORE the tool loops, because both of them stamp it. The legacy
	// expanded projection types this key on the tool model itself
	// (ToolValidatedDetails.project_id is required, and
	// get_application_version_details_expanded forwards the caller's project
	// into every entry), so the SDK reads it on each tool and a sub-agent tool
	// without it names an application the runtime cannot then locate: the
	// child lives in a tenant schema, and the id alone does not say which.
	// Only the legacy-era `application_tools` branch below used to carry it,
	// and no schema this service builds has that table — so on every deployment
	// of this branch the key was absent from every tool.

	// Fetch tools from entity_tool_mapping
	tools := make([]map[string]any, 0)
	toolRows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT etm.tool_id, etm.entity_type, COALESCE(etm.selected_tools::text, '{}'),
			t.name, t.type, t.settings, etm.keep_ready
		FROM %s.entity_tool_mapping etm
		LEFT JOIN %s.elitea_tools t ON t.id = etm.tool_id
		WHERE etm.entity_version_id = $1
		ORDER BY etm.id`, s, s), versionID)
	if err == nil {
		defer toolRows.Close()
		for toolRows.Next() {
			var toolID objectids.ToolkitID
			var entityType, selectedToolsStr string
			var tName, tType *string
			var tConfig []byte
			var keepReady bool
			if err := toolRows.Scan(&toolID, &entityType, &selectedToolsStr, &tName, &tType, &tConfig, &keepReady); err != nil {
				continue
			}
			var selectedTools any
			// selectedToolsStr is COALESCE'd DB JSON — cannot fail
			_ = json.Unmarshal([]byte(selectedToolsStr), &selectedTools)
			var config map[string]any
			if tConfig != nil {
				// tConfig is DB-stored JSON — cannot fail
				_ = json.Unmarshal(tConfig, &config)
			}
			if config == nil {
				config = map[string]any{}
			}

			// Expand configurations in settings
			expandedSettings := h.expandToolSettings(ctx, s, projectID, config, secretsHandler)

			tool := map[string]any{
				"id":             toolID,
				"tool_id":        toolID,
				"entity_type":    entityType,
				"selected_tools": selectedTools,
				"settings":       expandedSettings,
				"project_id":     projectID,
			}
			if tName != nil {
				tool["name"] = *tName
			}
			if tType != nil {
				tool["type"] = *tType
			}
			if keepReady {
				// "Keep ready" (ADR-0073), only when on: absent reads as off.
				tool["keep_ready"] = true
			}
			tools = append(tools, tool)
		}
	}

	authorIDStr := ""
	if authorID != nil {
		authorIDStr = authorID.String()
	}

	// The legacy runtime's sub-agent rows, on a legacy-migrated tenant only
	// (legacyApplicationTools probes for the table).
	legacyTools, err := legacyApplicationTools(ctx, h.pool, s, versionID, map[string]any{"author_id": authorIDStr, "project_id": projectID})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	tools = append(tools, legacyTools...)

	variables, err := h.versionVariables(ctx, s, versionID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	attachedSkills, err := h.versionAttachedSkills(ctx, s, versionID, agentType)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	metaMap, _ := meta.(map[string]any)

	resp := map[string]any{
		"id":                    id.String(),
		"application_id":        appID.String(),
		"name":                  name,
		"status":                status,
		"created_at":            createdAt,
		"agent_type":            agentType,
		"instructions":          instrVal,
		"welcome_message":       welcomeVal,
		"llm_settings":          llmSettings,
		"meta":                  meta,
		"discovery_off":         discoveryOffOf(meta),
		"conversation_starters": starters,
		"pipeline_settings":     pipelineSettings,
		"author_id":             authorIDStr,
		"tools":                 tools,
		// #345 — the SDK reads this expanded detail too, and it answered a
		// hardcoded empty list here as well.
		"tags":            h.versionTagsOrEmpty(ctx, s, versionID),
		"variables":       variables,
		"icon_meta":       iconMetaFromMeta(metaMap),
		"is_forked":       isForkedFromMeta(metaMap),
		"attached_skills": attachedSkills,
	}
	h.addWeakDescription(ctx, s, appID.String(), resp)
	writeJSON(w, http.StatusOK, resp)
}

// iconMetaFromMeta mirrors ApplicationVersionDetailModel.set_icon_meta
// (legacy/plugins/elitea_core/models/pd/version.py:288-295): the value lives
// inside the `meta` JSONB under `icon_meta`, and a missing or falsy value
// becomes an empty object rather than null. `meta` keeps its own copy — the
// legacy runtime does not strip the key.
func iconMetaFromMeta(meta map[string]any) map[string]any {
	value, ok := meta["icon_meta"].(map[string]any)
	if !ok || value == nil {
		return map[string]any{}
	}
	return value
}

// isForkedFromMeta mirrors ApplicationVersionDetailModel.set_is_forked
// (legacy/plugins/elitea_core/models/pd/version.py:282-287): true when `meta`
// carries BOTH `parent_entity_id` and `parent_project_id`. The legacy runtime
// tests key presence and never inspects the values, so a null value still
// yields true.
func isForkedFromMeta(meta map[string]any) bool {
	_, hasEntity := meta["parent_entity_id"]
	_, hasProject := meta["parent_project_id"]
	return hasEntity && hasProject
}

// versionVariables reads the version's variables in the shape the SDK iterates.
//
// The SDK indexes `var['name']` directly
// (elitea_sdk/runtime/clients/client.py:819-821), so a missing `name` key
// raises there rather than degrading. `value` is emitted as "" and never null
// for the same reason, which also matches the legacy runtime: its
// ApplicationVariableDetailedModel types `value` as a non-optional str.
func (h *Handler) versionVariables(ctx context.Context, schema, versionID string) ([]map[string]any, error) {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT name, COALESCE(value, '')
		FROM %s.application_variables
		WHERE application_version_id = $1
		ORDER BY id`, schema), versionID)
	if err != nil {
		return nil, apierr.Internal("could not read the version variables")
	}
	defer rows.Close()

	variables := make([]map[string]any, 0)
	for rows.Next() {
		var variableName, variableValue string
		if err := rows.Scan(&variableName, &variableValue); err != nil {
			return nil, apierr.Internal("could not read the version variables")
		}
		variables = append(variables, map[string]any{
			"name":  variableName,
			"value": variableValue,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, apierr.Internal("could not read the version variables")
	}
	return variables, nil
}

// versionAttachedSkills reads the skill registry the SDK binds `load_skill`
// against.
//
// The key is `attached_skills`, NOT `skills`. The legacy runtime builds a 7-key
// `skills` list, then `apply_runtime_skills`
// (legacy/plugins/elitea_core/utils/skill_utils.py:1547-1567) replaces it: it
// appends this 5-key projection under `attached_skills` and POPS `skills`
// entirely. The SDK reads only the new key
// (elitea_sdk/runtime/tools/application.py:453-454), so emitting `skills`
// would serve a key no consumer reads and omit the one that binds the tools.
//
// Two legacy filter rules are reproduced:
//   - a pipeline contributes no skills at all;
//   - a skill with no name, or with blank instructions, is dropped, because
//     `load_skill` could neither name nor serve it.
func (h *Handler) versionAttachedSkills(
	ctx context.Context,
	schema, versionID, agentType string,
) ([]map[string]any, error) {
	attached := make([]map[string]any, 0)
	if agentType == "pipeline" {
		return attached, nil
	}

	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT mapping.skill_id,
			skill.name,
			skill.description,
			COALESCE(version.instructions, ''),
			COALESCE(version.meta -> 'icon_meta', 'null'::jsonb)::text
		FROM %s.entity_skill_mapping AS mapping
		JOIN %s.skills AS skill ON skill.id = mapping.skill_id
		LEFT JOIN %s.skill_versions AS version ON version.id = mapping.skill_version_id
		WHERE mapping.entity_version_id = $1
			AND mapping.entity_type = 'agent'
		ORDER BY mapping.id`, schema, schema, schema), versionID)
	if err != nil {
		return nil, apierr.Internal("could not read the attached skills")
	}
	defer rows.Close()

	for rows.Next() {
		var skillID objectids.SkillID
		var skillName, skillDescription, instructions, iconMetaJSON string
		if err := rows.Scan(&skillID, &skillName, &skillDescription, &instructions, &iconMetaJSON); err != nil {
			return nil, apierr.Internal("could not read the attached skills")
		}
		if skillName == "" || strings.TrimSpace(instructions) == "" {
			continue
		}
		var iconMeta any
		// The column is DB-stored JSON, coalesced to 'null' — it cannot be invalid.
		_ = json.Unmarshal([]byte(iconMetaJSON), &iconMeta)
		attached = append(attached, map[string]any{
			"skill_id":     skillID,
			"name":         skillName,
			"description":  skillDescription,
			"icon_meta":    iconMeta,
			"instructions": instructions,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, apierr.Internal("could not read the attached skills")
	}
	return attached, nil
}

// expandToolSettings expands configuration references in tool settings.
// For fields like "github_configuration": {"elitea_title": "...", "private": ...},
// it fetches the full configuration from the database and resolves secrets.
func (h *Handler) expandToolSettings(ctx context.Context, schema, projectID string, settings map[string]any, secretsHandler *secrets.Handler) map[string]any {
	expanded := make(map[string]any, len(settings))
	for k, v := range settings {
		expanded[k] = v
	}

	for key, val := range settings {
		if !strings.HasSuffix(key, "_configuration") {
			continue
		}
		ref, ok := val.(map[string]any)
		if !ok {
			continue
		}
		title, _ := ref["elitea_title"].(string)
		if title == "" {
			continue
		}
		private, _ := ref["private"].(bool)

		// Look up configuration by elitea_title
		var configID objectids.ConfigurationID
		var configType, configProjectID string
		var configData []byte
		var configShared bool

		err := h.pool.QueryRow(ctx, fmt.Sprintf(`
			SELECT id, type, project_id, data, shared
			FROM %s.configuration
			WHERE elitea_title = $1
			LIMIT 1`, schema), title).Scan(
			&configID, &configType, &configProjectID, &configData, &configShared,
		)
		if err != nil {
			// Try shared configs if private lookup fails
			if private {
				continue
			}
			err = h.pool.QueryRow(ctx, fmt.Sprintf(`
				SELECT id, type, project_id, data, shared
				FROM %s.configuration
				WHERE elitea_title = $1 AND shared = true
				LIMIT 1`, schema), title).Scan(
				&configID, &configType, &configProjectID, &configData, &configShared,
			)
			if err != nil {
				continue
			}
		}

		var data map[string]any
		// configData is DB-stored JSON from the configuration table — cannot be invalid
		_ = json.Unmarshal(configData, &data)
		if data == nil {
			data = map[string]any{}
		}

		// Resolve secrets in data
		for dk, dv := range data {
			sv, ok := dv.(string)
			if !ok {
				continue
			}
			if strings.HasPrefix(sv, "{{secret.") {
				resolved, err := secretsHandler.ResolveSecretValueReturned(ctx, projectID, sv)
				if err == nil {
					data[dk] = resolved
				}
			}
		}

		// Build expanded configuration
		expandedConfig := make(map[string]any)
		expandedConfig["private"] = private
		expandedConfig["elitea_title"] = title
		expandedConfig["configuration_uuid"] = configID.String()
		expandedConfig["configuration_project_id"] = configProjectID
		expandedConfig["configuration_type"] = configType
		for dk, dv := range data {
			expandedConfig[dk] = dv
		}
		expanded[key] = expandedConfig
	}

	return expanded
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	// connection already committed; ignore write error
	_ = json.NewEncoder(w).Encode(v)
}

// checkVersionNames refuses a version name over the entity name limit in any
// entry of a `versions` array (issue 1968); the error names the entry.
func checkVersionNames(versions []any) error {
	for i, entry := range versions {
		vBody, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if name, ok := vBody["name"].(string); ok {
			if err := entitylimits.CheckName(fmt.Sprintf("versions[%d].name", i), name); err != nil {
				return err
			}
		}
	}
	return nil
}
