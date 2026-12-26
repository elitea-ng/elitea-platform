package guidswitch

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/idforms"
)

// ErrNoObject is what a TextRewriter returns when a number in the key names no
// object. The engine then applies the on_deleted rule of the column to the row.
var ErrNoObject = errors.New("guidswitch: the key names an object that does not exist")

// ScopeVia gives the project of a row from another table, for a table that has
// no project column of its own. The project is read once, before the first
// column is converted (the map step), into elitea_switch.scope_snapshot. The
// converted tables may then change in any order. The check, which changes
// nothing, reads the same query directly.
type ScopeVia struct {
	// Name is the key of the snapshot. Columns that share a snapshot share a name.
	Name string
	// Table must exist for the snapshot to be taken ("schema.table").
	Table string
	// Snapshot is a query of two columns: the key of the row and its project number.
	Snapshot string
	// Key is a SQL expression over the columns of the converted row; it gives the
	// key that Snapshot lists.
	Key string
}

// refreshRowProject is the project of a row whose project is a number in text.
const refreshRowProject = `CASE WHEN project_id ~ '^[0-9]{1,18}$' THEN project_id::bigint END`

// DefaultRules are the decisions for the columns that the list leaves open. They
// come from the writers of the columns and from ADR-0068. The command reads
// them first and then the file of -rules, which can replace one key.
func DefaultRules() Rules {
	const executionKey = `execution_id || '/' || generation::text`
	execution := func(key string) ScopeVia {
		return ScopeVia{
			Name:  "execution_resource_project",
			Table: "elitea_runtime.execution_jobs",
			// The toolkits, agents and versions of a run live in the resource project.
			// The projection project only says where the run is shown.
			Snapshot: `SELECT execution_id || '/' || generation::text, resource_project_id FROM elitea_runtime.execution_jobs`,
			Key:      key,
		}
	}
	// The participants of a run are those of its chat, and the chat is in the
	// projection project: the project where the run is shown.
	chatOfRun := ScopeVia{
		Name:     "execution_projection_project",
		Table:    "elitea_runtime.execution_jobs",
		Snapshot: `SELECT execution_id || '/' || generation::text, projection_project_id FROM elitea_runtime.execution_jobs`,
		Key:      executionKey,
	}
	// One agent of a project: the project of the row is the one project that the
	// same section names.
	platform := func(name, key string) ScopeVia {
		return ScopeVia{
			Name:  name,
			Table: "centry.platform_config",
			Snapshot: `SELECT section, (CASE WHEN jsonb_typeof(value) = 'array' THEN value -> 0 ELSE value END) #>> '{}'
  FROM centry.platform_config
 WHERE key = '` + key + `' AND (jsonb_typeof(value) <> 'array' OR jsonb_array_length(value) = 1)
   AND (CASE WHEN jsonb_typeof(value) = 'array' THEN value -> 0 ELSE value END) #>> '{}' ~ '^[0-9]{1,18}$'`,
			Key: `section`,
		}
	}
	pipelineRun := ScopeVia{
		Name:     "pipeline_run_project",
		Table:    "public.pipeline_runs",
		Snapshot: `SELECT execution_id, project_id FROM public.pipeline_runs WHERE project_id ~ '^[0-9]{1,18}$'`,
		Key:      `execution_id`,
	}
	gate := ScopeVia{
		Name:     "release_gate_project",
		Table:    "elitea_lifecycle.release_gates",
		Snapshot: `SELECT id, tenant_project_id FROM elitea_lifecycle.release_gates`,
		Key:      `gate_id::text`,
	}

	// The evidence of the use of a grant is keyed by the grant, whose toolkit has no
	// project of its own. The project is the grant's, or else the one the evidence
	// row itself names, read before any column is converted. A key that names no
	// grant and has no project is removed like the key of any object that is gone.
	grantUse := ScopeVia{
		Name:  "credential_grant_project",
		Table: "elitea_identity.credential_use_grants",
		Snapshot: `SELECT agent_binding_id::text || '/' || toolkit_id::text || '/' || credential_reference_id::text, tenant_project_id
  FROM elitea_identity.credential_use_grants
UNION ALL SELECT credential_id, project_id FROM elitea_identity.credential_last_use WHERE kind = 'credential_grant' AND project_id IS NOT NULL
UNION ALL SELECT credential_id, project_id FROM elitea_identity.credential_review_state WHERE kind = 'credential_grant' AND project_id IS NOT NULL`,
		Key: `credential_id`,
	}

	// The agents and teams that a rule of the gateway names have a number in one
	// project, and the entry names that project: it lists exactly one project in
	// `scope` (the governance CRUD refuses an agent list otherwise), or, in a row
	// written by hand, at the top of the data. The project is read before the
	// lists of projects are converted, so the order of the paths does not matter.
	governanceProject := ScopeVia{
		Name:  "governance_scope_project",
		Table: "gateway.governance_config",
		Snapshot: `SELECT id::text, COALESCE(
    CASE WHEN jsonb_typeof(data #> '{scope,project_ids}') = 'array' AND jsonb_array_length(data #> '{scope,project_ids}') = 1
              AND data #>> '{scope,project_ids,0}' ~ '^[0-9]{1,18}$' THEN (data #>> '{scope,project_ids,0}')::bigint END,
    CASE WHEN jsonb_typeof(data -> 'project_ids') = 'array' AND jsonb_array_length(data -> 'project_ids') = 1
              AND data #>> '{project_ids,0}' ~ '^[0-9]{1,18}$' THEN (data #>> '{project_ids,0}')::bigint END)
  FROM gateway.governance_config
 WHERE data ?| ARRAY['scope', 'project_ids']`,
		Key: `id::text`,
	}

	// What an entity kind of a pin, a like, a folder item or a change set means.
	object := func(column string) string {
		return `CASE ` + column + ` WHEN 'application' THEN 'agent' WHEN 'agent' THEN 'agent' WHEN 'pipeline' THEN 'agent'
 WHEN 'toolkit' THEN 'toolkit' WHEN 'mcp' THEN 'toolkit' WHEN 'skill' THEN 'skill' WHEN 'conversation' THEN 'chat' END`
	}
	// A pin also names a configuration.
	pinObject := func(column string) string {
		return `CASE ` + column + ` WHEN 'configuration' THEN 'configuration' ELSE (` + object(column) + `) END`
	}
	// A participant of a chat names an agent, a skill, a toolkit, a configuration or
	// a person (entity_name = 'user').
	participantObject := func(column string) string {
		return `CASE ` + column + ` WHEN 'user' THEN 'user' ELSE (` + object(column) + `) END`
	}
	version := func(column string) string {
		return `CASE ` + column + ` WHEN 'application' THEN 'agent_version' WHEN 'agent' THEN 'agent_version' WHEN 'pipeline' THEN 'agent_version'
 WHEN 'skill' THEN 'skill_version' END`
	}
	// The settings of a DeepWiki or Inventory toolkit name a configuration or
	// other toolkits. Another type can use the same key for text of its own, and an
	// old row can hold a name where the number belongs: only a number moves.
	settingOf := func(types, key, kind string) string {
		return `CASE WHEN type IN (` + types + `) AND settings ->> '` + key + `' ~ '^[0-9]{1,18}$' THEN '` + kind + `' END`
	}
	const (
		wikis          = `'wikis_Wikis', 'deepwiki_Deepwiki', 'wikis', 'deepwiki'`
		wikiSearch     = `'wikis_query', 'deepwiki_query', 'DeepwikiQuery', 'deepwiki-query'`
		inventoryFinds = `'inventory_search'`
	)
	inventorySources := `CASE WHEN type = 'inventory' THEN 'toolkit' END`
	// A composed key: the numbers in it are rewritten by a rewriter, so the
	// column has no kind of its own for a plain number.
	noKind := `NULL::text`
	// The key of a personal token is the number of its token. The other kinds of
	// credential hold composed keys, which the rewriter reads.
	patToken := `CASE kind WHEN 'pat' THEN 'token' END`
	noScope := `NULL::bigint`

	rules := Rules{
		Via: map[string]ScopeVia{
			"shared elitea_lifecycle.release_gate_runs.application_version_id": gate,
			"shared elitea_lifecycle.release_gate_runs.dataset_id":             gate,
			"shared elitea_lifecycle.release_gate_runs.eval_run_id":            gate,
			"shared elitea_runtime.agent_execution_jobs.application_id":        execution(executionKey),
			"shared elitea_runtime.agent_execution_jobs.participant_id":        chatOfRun,
			"shared elitea_runtime.agent_execution_jobs.addressed_to":          chatOfRun,
			"shared elitea_runtime.index_ingest_jobs.toolkit_id":               execution(executionKey),
			"shared elitea_runtime.code_platform_toolkit_children.toolkit_id":  execution(`child_execution_id || '/' || child_generation::text`),
			"shared public.pipeline_runs.application_id":                       pipelineRun,
			"shared public.pipeline_runs.version_id":                           pipelineRun,
			"shared elitea_identity.credential_last_use.credential_id":         grantUse,
			"shared elitea_identity.credential_review_state.credential_id":     grantUse,
			"shared gateway.governance_config.data $.agent_ids[*]":             governanceProject,
			"shared gateway.governance_config.data $.scope.agent_ids[*]":       governanceProject,
			"shared gateway.governance_config.data $.scope.team_ids[*]":        governanceProject,
			"shared gateway.governance_config.data $.team_ids[*]":              governanceProject,
			"shared centry.platform_config.value $ (key = scope_agent_ids)":    platform("platform_scope_project", "scope_project_ids"),
			"shared centry.platform_config.value $ (key = support_agent_id)":   platform("platform_support_project", "support_agent_project_id"),
		},
		Scope: map[string]string{
			// The poller of Inventory sources keeps the project, the Inventory toolkit and
			// the source toolkit of a row as text, so the project of the row is the number
			// in its own project_id. The project column is rewritten last (BuildPlan).
			"shared elitea_runtime.inventory_refresh_sources.toolkit_id": refreshRowProject,
			"shared elitea_runtime.inventory_refresh_sources.source_id":  refreshRowProject,
			"shared elitea_runtime.inventory_refresh_grants.toolkit_id":  refreshRowProject,
			"shared elitea_runtime.inventory_refresh_grants.source_id":   refreshRowProject,
			// The table has two project columns. The toolkits of a run are in the
			// resource project.
			"shared elitea_runtime.execution_jobs.memory_toolkit_ids": `resource_project_id`,
			// Composed keys, and a key of a project: no plain number goes through the
			// project lookup of the column.
			"shared elitea_runtime.schema_migrations.target_id":                    noScope,
			"shared elitea_runtime.external_condition_rate_budgets.credential_key": noScope,
		},
		Kind: map[string]string{
			"shared centry.social_pins.entity_id":        pinObject("entity"),
			"project social_pins.entity_id":              pinObject("entity_name"),
			"project social_likes.entity_id":             object("entity_name"),
			"project social_feedbacks.entity_id":         object("entity_name"),
			"project project_entity_pins.entity_id":      object("entity_kind"),
			"project project_folder_items.entity_id":     object("entity_kind"),
			"project builder_changesets.entity_id":       object("entity_type"),
			"project builder_changesets.version_id":      version("entity_type"),
			"project chat_participants.entity_meta $.id": participantObject("entity_name"),
			// The participant that a chat was started for: its kind is in the same document.
			"project chat_conversations.meta $.single_participant.entity_meta.id":     participantObject(`meta #>> '{single_participant,entity_name}'`),
			"project elitea_tools.settings $.code_toolkit":                            settingOf(wikis, "code_toolkit", KindConfiguration),
			"project elitea_tools.settings $.code_repository":                         settingOf(wikis, "code_repository", KindConfiguration),
			"project elitea_tools.settings $.toolkit_configuration_code_toolkit":      settingOf(wikis, "toolkit_configuration_code_toolkit", KindConfiguration),
			"project elitea_tools.settings $.toolkit_configuration_code_repository":   settingOf(wikis, "toolkit_configuration_code_repository", KindConfiguration),
			"project elitea_tools.settings $.wikis_toolkit":                           settingOf(wikiSearch, "wikis_toolkit", KindToolkit),
			"project elitea_tools.settings $.deepwiki_toolkit":                        settingOf(wikiSearch, "deepwiki_toolkit", KindToolkit),
			"project elitea_tools.settings $.toolkit_configuration_wikis_toolkit":     settingOf(wikiSearch, "toolkit_configuration_wikis_toolkit", KindToolkit),
			"project elitea_tools.settings $.toolkit_configuration_deepwiki_toolkit":  settingOf(wikiSearch, "toolkit_configuration_deepwiki_toolkit", KindToolkit),
			"project elitea_tools.settings $.inventory_toolkit":                       settingOf(inventoryFinds, "inventory_toolkit", KindToolkit),
			"project elitea_tools.settings $.toolkit_configuration_inventory_toolkit": settingOf(inventoryFinds, "toolkit_configuration_inventory_toolkit", KindToolkit),
			"project elitea_tools.settings $.sources[*]":                              inventorySources,
			"project elitea_tools.settings $.toolkit_configuration_sources[*]":        inventorySources,
			"project elitea_tools.settings $.source_configs.~":                        inventorySources,
			"project elitea_tools.settings $.toolkit_configuration_source_configs.~":  inventorySources,
			// What a chat template adds to a new chat. The entity is in the project of
			// its row (entity_project_id), which is the only project column.
			"shared elitea_chat.chat_template_participants.entity_id": object("kind"),
			"shared elitea_lifecycle.attestations.subject_id":         `CASE subject_type WHEN 'agent' THEN 'agent' WHEN 'toolkit' THEN 'toolkit' WHEN 'release' THEN 'release' WHEN 'connector' THEN 'connector_request' END`,
			"shared elitea_runtime.execution_suspensions.scope_key":   `CASE scope WHEN 'project' THEN 'project' WHEN 'agent' THEN 'agent' END`,
			"shared elitea_runtime.schema_migrations.target_id":       `CASE target_kind WHEN 'tenant' THEN 'project' END`,

			"shared elitea_runtime.external_condition_rate_budgets.credential_key": noKind,
			"shared elitea_runtime.external_condition_targets.credential_key":      noKind,
			// The key of a credential: a plain number is a personal token (kind pat);
			// the other keys are composed and only the rewriter reads them.
			"shared elitea_identity.credential_last_use.credential_id":     patToken,
			"shared elitea_identity.credential_review_state.credential_id": patToken,
		},
		TextScoped: map[string]ScopedTextRewriter{
			"shared elitea_identity.credential_last_use.credential_id":     rewriteCredentialUseKey,
			"shared elitea_identity.credential_review_state.credential_id": rewriteCredentialUseKey,
			// The report's key of an item: version/toolkit[/tool], the key of a grant,
			// or an egress entry (rules_keys.go).
			"shared elitea_lifecycle.permission_trimming_candidates.item_key": rewritePermissionTrimmingKey,
			"shared elitea_lifecycle.permission_trimming_observed.item_key":   rewritePermissionTrimmingKey,
		},
		Text: map[string]TextRewriter{
			// "shared" and "agentstate" name a part that has no project.
			"shared elitea_lifecycle.attestations.subject_id":   func(old string, _ Resolver) (string, error) { return old, nil },
			"shared elitea_runtime.schema_migrations.target_id": func(old string, _ Resolver) (string, error) { return old, nil },
			// The scope of a suspension that is not a project or an agent keeps its key.
			"shared elitea_runtime.execution_suspensions.scope_key":                func(old string, _ Resolver) (string, error) { return old, nil },
			"shared elitea_runtime.external_condition_rate_budgets.credential_key": rewriteToolkitCredential,
			"shared elitea_runtime.external_condition_targets.credential_key":      rewriteToolkitCredential,
			// The row id of the vault: "project-<n>", or "admin".
			"shared centry.secrets_data.id":                                        rewriteVaultRowKey,
			"shared centry.secrets_key.id":                                         rewriteVaultRowKey,
			"shared elitea_runtime.execution_jobs.idempotency_scope":               rewriteIdempotencyScope,
			"shared elitea_runtime.agent_admission_reservations.idempotency_scope": rewriteIdempotencyScope,
			// The member scope of the budget ledger: "<project>:<user>" (counters.go).
			"shared gateway.llm_budget_accumulators.scope_id": RewriteBudgetScopeID,
			// Object keys (rules_keys.go): one holds the project in front, two hold none.
			"shared elitea_runtime.run_step_content_pending.object_key": checkedKey(runStepContentKey),
			"shared elitea_runtime.code_debug_artifacts.object_key":     checkedKey(debugArtifactKey),
			"shared elitea_runtime.workspace_segments.object_key":       rewriteWorkspaceSegmentKey,
		},
		Later: map[string]string{
			"shared elitea_runtime.security_signal_counters.group_key":  "story #4480 (SIEM version 2): the parts of the key depend on the rule, and the counters cover a short window",
			"project delegation_grants.grant_set $.toolkits[*].key":     grantSetsLater,
			"project delegation_grants.omitted $[*].toolkit":            grantSetsLater,
			"project delegation_grants.requested_set $.toolkits[*].key": grantSetsLater,
		},
	}
	rules = rules.Merge(marketplaceRules())
	rules = rules.Merge(proposalRules())
	rules = rules.Merge(chatSyncRules())
	rules = rules.Merge(otherProjectRules())
	rules = rules.Merge(snapshotRules())
	return rules
}

// Resolver finds the GUID of an object by its number.
type Resolver func(kind string, project, number int64) (guid string, found bool, err error)

// rewriteToolkitCredential rewrites "toolkit:<project>:<toolkit>". Any other
// form (a key of another kind of credential) has no number of an object in it
// and stays as it is.
func rewriteToolkitCredential(old string, resolve Resolver) (string, error) {
	rest, ok := strings.CutPrefix(old, "toolkit:")
	if !ok {
		return old, nil
	}
	projectText, toolkitText, ok := strings.Cut(rest, ":")
	if !ok {
		return old, nil
	}
	project, err1 := strconv.ParseInt(projectText, 10, 64)
	toolkit, err2 := strconv.ParseInt(toolkitText, 10, 64)
	if err1 != nil || err2 != nil {
		return old, nil
	}
	projectGUID, found, err := resolve(KindProject, project, project)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%w: project %d", ErrNoObject, project)
	}
	toolkitGUID, found, err := resolve(KindToolkit, project, toolkit)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%w: toolkit %d of project %d", ErrNoObject, toolkit, project)
	}
	return "toolkit:" + projectGUID + ":" + toolkitGUID, nil
}

// Merge adds the rules of other to r. A key of other replaces the same key of r.
func (r Rules) Merge(other Rules) Rules {
	merge := func(a, b map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range a {
			out[k] = v
		}
		for k, v := range b {
			out[k] = v
		}
		return out
	}
	r.Kind = merge(r.Kind, other.Kind)
	r.Scope = merge(r.Scope, other.Scope)
	r.Later = merge(r.Later, other.Later)
	via := map[string]ScopeVia{}
	for k, v := range r.Via {
		via[k] = v
	}
	for k, v := range other.Via {
		via[k] = v
	}
	r.Via = via
	text := map[string]TextRewriter{}
	for k, v := range r.Text {
		text[k] = v
	}
	for k, v := range other.Text {
		text[k] = v
	}
	r.Text = text
	scoped := map[string]ScopedTextRewriter{}
	for k, v := range r.TextScoped {
		scoped[k] = v
	}
	for k, v := range other.TextScoped {
		scoped[k] = v
	}
	r.TextScoped = scoped
	return r
}

// rewriteIdempotencyScope rewrites "<project>/<project>/<user>": the two
// projects become GUIDs, the user stays. Any other form stays as it is.
func rewriteIdempotencyScope(old string, resolve Resolver) (string, error) {
	parts := strings.Split(old, "/")
	if len(parts) != 3 {
		return old, nil
	}
	for i := 0; i < 2; i++ {
		number, err := strconv.ParseInt(parts[i], 10, 64)
		if err != nil {
			return old, nil
		}
		guid, found, err := resolve(KindProject, number, number)
		if err != nil {
			return "", err
		}
		if !found {
			return "", fmt.Errorf("%w: project %d", ErrNoObject, number)
		}
		parts[i] = guid
	}
	return strings.Join(parts, "/"), nil
}

// rewriteVaultRowKey rewrites the row id of a vault, "project-<n>", to
// "project-<guid>". The vault of the platform ("admin") has no project and
// keeps its id. "project-0" is the id a handler once wrote by mistake for the
// platform; no project has the number 0, so it stays as it is. The wrapped
// project key and the encrypted data do not name the row, so nothing else changes.
func rewriteVaultRowKey(old string, resolve Resolver) (string, error) {
	digits, ok := strings.CutPrefix(old, "project-")
	if !ok {
		return old, nil
	}
	number, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || strconv.FormatInt(number, 10) != digits {
		return old, nil
	}
	if number == 0 {
		return old, nil
	}
	guid, found, err := resolve(KindProject, number, number)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%w: project %d", ErrNoObject, number)
	}
	return idforms.ProjectVaultRowID(guid), nil
}

var (
	uuidText      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	secretKeyHead = regexp.MustCompile(`^([0-9]{1,18}):(.+)$`)
)

// rewriteCredentialUseKey rewrites the credential id of the evidence tables
// (credential_last_use, credential_review_state):
//
//	toolkit_secret   "<project>:<secret name>"                   -> the project becomes a GUID
//	credential_grant "<binding uuid>/<toolkit>/<reference uuid>" -> the toolkit becomes a GUID
//
// The other kinds hold an id that stays (a token number, a uuid). The grant key
// has no project of its own, so the toolkit is read in the project of the grant
// (DefaultRules reads it from the grant table, or from the evidence row itself,
// before any column is converted). A grant key with no project cannot be read,
// and is treated as a key of an object that is gone.
func rewriteCredentialUseKey(old string, project int64, hasProject bool, resolve Resolver) (string, error) {
	if parts := strings.Split(old, "/"); len(parts) == 3 && uuidText.MatchString(parts[0]) && uuidText.MatchString(parts[2]) {
		toolkit, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return old, nil
		}
		if !hasProject {
			return "", fmt.Errorf("%w: the grant key %q has no project to read the toolkit in", ErrNoObject, "toolkit "+parts[1])
		}
		guid, found, err := resolve(KindToolkit, project, toolkit)
		if err != nil {
			return "", err
		}
		if !found {
			return "", fmt.Errorf("%w: toolkit %d of project %d", ErrNoObject, toolkit, project)
		}
		return idforms.GrantUseKey(parts[0], guid, parts[2]), nil
	}
	if m := secretKeyHead.FindStringSubmatch(old); m != nil {
		number, _ := strconv.ParseInt(m[1], 10, 64)
		guid, found, err := resolve(KindProject, number, number)
		if err != nil {
			return "", err
		}
		if !found {
			return "", fmt.Errorf("%w: project %d", ErrNoObject, number)
		}
		return idforms.ToolkitSecretKey(guid, m[2]), nil
	}
	return old, nil
}
