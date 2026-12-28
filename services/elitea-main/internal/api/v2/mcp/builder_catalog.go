package mcp

import (
	"sort"
	"strings"
	"sync"
)

const internalBuilderCategory = "elitea_core/builder"

type internalBuilderOperation string

const (
	internalBuilderFind                 internalBuilderOperation = "find"
	internalBuilderRead                 internalBuilderOperation = "read"
	internalBuilderPropose              internalBuilderOperation = "propose"
	internalBuilderApply                internalBuilderOperation = "apply"
	internalBuilderRef                  internalBuilderOperation = "ref"
	internalBuilderGetPipelineDocs      internalBuilderOperation = "get_pipeline_docs"
	internalBuilderDraftPipelineInit    internalBuilderOperation = "draft_pipeline_init"
	internalBuilderAddOrUpdateNodes     internalBuilderOperation = "add_or_update_nodes"
	internalBuilderConnectEdges         internalBuilderOperation = "connect_edges"
	internalBuilderValidatePipelineYAML internalBuilderOperation = "validate_pipeline_yaml"
	internalBuilderSavePipeline         internalBuilderOperation = "save_pipeline"
	internalBuilderRunPipeline          internalBuilderOperation = "run_pipeline"
	// internalBuilderReferenceAlias is get_elitea_core_builder_reference of the
	// applications category: get_pipeline_docs with the topic optional.
	internalBuilderReferenceAlias internalBuilderOperation = "builder_reference"
)

const (
	maxBuilderFindLimit = 10
	skillsPathMaxLen    = 1024
)

var builderEntityTypes = []string{
	"agent",
	"pipeline",
	"skill",
	"project_context",
	"toolkit",
	"model",
	"configuration",
	"operation",
}

func internalBuilderTools() []Tool {
	id := func(description string) map[string]any { return guidProperty(description) }
	entityTypeProp := enumProperty(
		"Entity type to inspect or modify.",
		builderEntityTypes...,
	)
	opProp := enumProperty("Proposed mutation kind.", "create", "update", "delete", "call")

	tools := []Tool{
		{
			Name:                     "builder_find",
			Description:              "Find compact candidates in the current project across agents, pipelines, skills, project context (the Project Context builder: entity_type project_context, read and change it with builder_read and builder_propose), toolkits, models, configurations, or advanced builder operations (limit <= 10). Includes a one-time session playbook.",
			permission:               "models.applications.applications.list",
			internalBuilderOperation: internalBuilderFind,
			InputSchema: objectSchema(map[string]any{
				"project_id":  id("Current project ID. The server verifies this value."),
				"entity_type": entityTypeProp,
				"query":       boundedStringProperty("Optional search substring or filter.", 0, 1024),
				"limit":       integerRangeProperty("Maximum candidates (1..10, default 10).", 1, maxBuilderFindLimit),
			}, "project_id", "entity_type"),
		},
		{
			Name:                     "builder_read",
			Description:              "Read the normalized redacted flat state and SHA-256 revision of one entity before proposing changes. For skills, also returns the package files manifest and manifest_sha256; pass file_path to read a UTF-8 text file's bounded content.",
			permission:               "models.applications.application.details",
			internalBuilderOperation: internalBuilderRead,
			InputSchema: objectSchema(map[string]any{
				"project_id":   id("Current project ID. The server verifies this value."),
				"entity_type":  entityTypeProp,
				"entity_id":    id("Entity ID (omit for project_context or operation)."),
				"version_id":   id("Optional version ID for agent, pipeline, or skill."),
				"operation_id": boundedStringProperty("Operation name when entity_type is operation.", 1, 128),
				"file_path":    boundedStringProperty("Optional skill package file path (when entity_type is skill) to include bounded UTF-8 content.", 1, skillsPathMaxLen),
			}, "project_id", "entity_type"),
		},
		{
			Name:                     "builder_propose",
			Description:              "Validate changes (limits, pipeline limits, composition cycles, optimistic lock, no raw secrets) and stage an idempotent, 30-minute changeset ready for builder_apply. For skills, supports multi-file authoring via files ([{path, content}]), rename_files ([{from, to}]), and delete_files ([path], marks destructive). Before a create, make sure the user has said what the entity is for; if not, ask them first (ask_user when available) and do not invent it.",
			permission:               "models.applications.version.update",
			internalBuilderOperation: internalBuilderPropose,
			InputSchema: objectSchema(map[string]any{
				"project_id":    id("Current project ID. The server verifies this value."),
				"entity_type":   entityTypeProp,
				"op":            opProp,
				"changes":       map[string]any{"type": "object", "additionalProperties": true, "description": "Fields to create or update, or arguments for operation call."},
				"entity_id":     id("Target entity ID for update/delete."),
				"version_id":    id("Target version ID for agent/pipeline/skill update."),
				"entity_name":   boundedStringProperty("Optional entity name or operation identifier.", 1, 255),
				"base_revision": map[string]any{"type": "string", "minLength": 64, "maxLength": 64, "pattern": "^[0-9a-fA-F]{64}$", "description": "SHA-256 revision returned by builder_read for optimistic locking."},
			}, "project_id", "entity_type", "op"),
		},
		{
			Name:                     "builder_apply",
			Description:              "Atomically apply a staged changeset once, re-checking RBAC, optimistic revision, and composition bounds, creating automatic version backups for agents/pipelines.",
			permission:               "models.applications.version.update",
			internalBuilderOperation: internalBuilderApply,
			InputSchema: objectSchema(map[string]any{
				"project_id":   id("Current project ID. The server verifies this value."),
				"changeset_id": map[string]any{"type": "string", "minLength": 32, "maxLength": 32, "pattern": "^[0-9a-fA-F]{32}$", "description": "32-character hex changeset ID returned by builder_propose."},
			}, "project_id", "changeset_id"),
		},
		{
			Name:                     "builder_ref",
			Description:              "Look up concise Elitea Builder playbooks, schemas, limits, or pipeline composition reference topics.",
			permission:               "models.applications.applications.list",
			internalBuilderOperation: internalBuilderRef,
			InputSchema: objectSchema(map[string]any{
				"project_id": id("Current project ID. The server verifies this value."),
				"topic":      boundedStringProperty("Reference topic (e.g. overview, agent, pipeline, pipeline:overview, pipeline:node:<type>, skill, project_context, toolkit, credentials, operations).", 1, 128),
			}, "project_id", "topic"),
		},
		{
			Name:                     "get_pipeline_docs",
			Description:              "Load concise on-demand pipeline YAML docs by topic (overview, state_and_mappings, node:<type>, example:etl) without bloating non-pipeline turns.",
			permission:               "models.applications.applications.list",
			internalBuilderOperation: internalBuilderGetPipelineDocs,
			InputSchema: objectSchema(map[string]any{
				"project_id": id("Current project ID. The server verifies this value."),
				"topic":      boundedStringProperty("Doc topic: overview, state_and_mappings, node:<type>, or example:etl.", 1, 128),
			}, "project_id", "topic"),
		},
		{
			Name:                     "draft_pipeline_init",
			Description:              "Initialize a 1-hour tenant-scoped pipeline draft session (new or cloned from an existing pipeline version).",
			permission:               "models.applications.applications.list",
			internalBuilderOperation: internalBuilderDraftPipelineInit,
			InputSchema: objectSchema(map[string]any{
				"project_id":     id("Current project ID. The server verifies this value."),
				"name":           boundedStringProperty("Pipeline name (required for new drafts).", 0, 255),
				"description":    boundedStringProperty("Optional pipeline description.", 0, 2000),
				"trigger":        enumProperty("Trigger type (default chat).", "chat", "schedule", "webhook"),
				"state":          map[string]any{"type": "object", "additionalProperties": true, "description": "Optional initial pipeline state map."},
				"application_id": id("Optional existing pipeline application ID to clone into this draft."),
				"version_id":     id("Optional version ID when cloning an existing pipeline."),
			}, "project_id"),
		},
		{
			Name:                     "add_or_update_nodes",
			Description:              "Atomically add or update up to 16 pipeline nodes in a draft session (<=128 total) with immediate schema, settings, Jinja2, and toolkit validation.",
			permission:               "models.applications.applications.list",
			internalBuilderOperation: internalBuilderAddOrUpdateNodes,
			InputSchema: objectSchema(map[string]any{
				"project_id":        id("Current project ID. The server verifies this value."),
				"draft_id":          boundedStringProperty("Draft session UUID returned by draft_pipeline_init.", 32, 64),
				"expected_revision": integerRangeProperty("Expected current draft revision for optimistic CAS.", 1, MaxPipelineDraftRevision),
				"nodes": map[string]any{
					"type":        "array",
					"minItems":    1,
					"maxItems":    maxBatchNodesPerCall,
					"items":       map[string]any{"type": "object", "additionalProperties": true},
					"description": "Batch of 1..16 node objects (each requires id and type).",
				},
			}, "project_id", "draft_id", "expected_revision", "nodes"),
		},
		{
			Name:                     "connect_edges",
			Description:              "Set entry_point and wire transitions, routes, default_output, parallel_branches, or map_worker edges on a draft session.",
			permission:               "models.applications.applications.list",
			internalBuilderOperation: internalBuilderConnectEdges,
			InputSchema: objectSchema(map[string]any{
				"project_id":        id("Current project ID. The server verifies this value."),
				"draft_id":          boundedStringProperty("Draft session UUID.", 32, 64),
				"expected_revision": integerRangeProperty("Expected current draft revision for optimistic CAS.", 1, MaxPipelineDraftRevision),
				"entry_point":       boundedStringProperty("Entry node ID.", 1, 128),
				"edges": map[string]any{
					"type":     "array",
					"maxItems": 256,
					"items": objectSchema(map[string]any{
						"from":      boundedStringProperty("Source node ID.", 1, 128),
						"to":        boundedStringProperty("Target node ID or END.", 1, 128),
						"kind":      enumProperty("Edge kind.", "transition", "route", "default_output", "parallel_branches", "map_worker"),
						"route_key": boundedStringProperty("Optional branch ID or HITL route key (approve|reject|edit|cancel).", 1, 64),
					}, "from", "to", "kind"),
					"description": "Edges to connect in the pipeline DAG.",
				},
			}, "project_id", "draft_id", "expected_revision", "entry_point", "edges"),
		},
		{
			Name:                     "validate_pipeline_yaml",
			Description:              "Validate a draft session or raw pipeline YAML against pipelinelimits, expansion bounds, composition cycles, and semantic rules.",
			permission:               "models.applications.application.details",
			internalBuilderOperation: internalBuilderValidatePipelineYAML,
			InputSchema: objectSchema(map[string]any{
				"project_id": id("Current project ID. The server verifies this value."),
				"draft_id":   boundedStringProperty("Draft session UUID to validate.", 32, 64),
				"yaml":       boundedStringProperty("Raw pipeline YAML string (mutually exclusive with draft_id).", 1, 512*1024),
			}, "project_id"),
		},
		{
			Name:                     "save_pipeline",
			Description:              "Validate and persist a pipeline draft session via builder_changesets audit trail (create, update_draft with backup, or new_version).",
			permission:               "models.applications.applications.list",
			internalBuilderOperation: internalBuilderSavePipeline,
			InputSchema: objectSchema(map[string]any{
				"project_id":        id("Current project ID. The server verifies this value."),
				"draft_id":          boundedStringProperty("Draft session UUID.", 32, 64),
				"expected_revision": integerRangeProperty("Expected current draft revision.", 1, MaxPipelineDraftRevision),
				"mode":              enumProperty("Save mode.", "create", "update_draft", "new_version"),
				"application_id":    id("Target pipeline application ID (for update_draft or new_version)."),
				"version_id":        id("Target pipeline version ID (for update_draft)."),
				"version_name":      boundedStringProperty("Optional version name (for new_version).", 1, 128),
			}, "project_id", "draft_id", "expected_revision", "mode"),
		},
		{
			Name:                     "run_pipeline",
			Description:              "Execute a saved pipeline version directly in the project.",
			permission:               "models.chat.messages.create",
			internalBuilderOperation: internalBuilderRunPipeline,
			InputSchema: objectSchema(map[string]any{
				"project_id":     id("Current project ID. The server verifies this value."),
				"application_id": id("Saved pipeline application ID."),
				"version_id":     id("Optional saved pipeline version ID."),
				"draft_id":       boundedStringProperty("Optional draft session UUID linked to a saved pipeline.", 32, 64),
				"task":           boundedStringProperty("Task input text for the pipeline run.", 0, 65536),
				"input_state":    map[string]any{"type": "object", "additionalProperties": true, "description": "Optional initial state object."},
			}, "project_id"),
		},
	}
	return tools
}

// BuilderRefDoc holds one reference topic served by builder_ref and session playbooks.
type BuilderRefDoc struct {
	Topic   string `json:"topic"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Body    string `json:"body"`
}

var (
	builderRefMu   sync.RWMutex
	builderRefDocs = map[string]BuilderRefDoc{
		"overview": {
			Topic:   "overview",
			Title:   "Elitea Unified Builder Workflow",
			Summary: "Find -> Read -> Propose -> Apply",
			Body:    "1. Call builder_find(entity_type, query?, limit<=10) to locate targets.\n2. Call builder_read(entity_type, entity_id?, version_id?) to get the flat state and 64-hex base_revision.\n3. Call builder_propose(entity_type, op, changes, base_revision?) to validate limits, cycles, and secrets and obtain changeset_id.\n4. Call builder_apply(changeset_id) to apply atomically with automatic version backup for agents/pipelines.\nCredentials/secrets MUST be entered in the credential form ({{secret.NAME}} references only; raw credentials are refused with CREDENTIALS_VIA_FORM).",
		},
		"agent": {
			Topic:   "agent",
			Title:   "Agent Schema & Rules",
			Summary: "Required: name, description; optional: instructions, llm_settings, variables, conversation_starters (<=4), welcome_message, tags, meta, agent_type, notes.",
			Body:    "Agents have application-level fields (name, description) and version-level fields (instructions, llm_settings, variables, conversation_starters, welcome_message, tags, meta, agent_type, notes). Updates automatically create a backup version before mutating instructions or version settings.",
		},
		"pipeline": {
			Topic:   "pipeline",
			Title:   "Pipeline Schema & Composition Bounds",
			Summary: "Required: name, instructions (YAML); enforces pipelinelimits and DAG cycle/depth bounds.",
			Body:    "Pipelines store YAML DAG definitions in instructions (max 512 KiB, max 128 nodes) and pipeline_settings. Cycles (A -> B -> A or self-recursion), depth violations, and raw secrets are refused at propose and apply time. Register PR 3-D pipeline node reference docs via RegisterBuilderRefDoc.",
		},
		"skill": {
			Topic:   "skill",
			Title:   "Skill Schema, Multi-File Packages & Versioning",
			Summary: "Required on create: name (lowercase slug), description, instructions (SKILL.md). Supports multi-file packages via files, rename_files, and delete_files.",
			Body:    "Do not guess a skill's purpose, audience or content: if the request leaves them open, ask the user first (ask_user when available). Skills use slug names (`[a-z0-9-]+`), description, instructions (`SKILL.md`), tags, meta, and run_settings.\nKeep SKILL.md concise as the orchestrator: split bulky documentation into `references/<topic>.md`, data/templates into `assets/<file>`, and executable Python helpers into `scripts/<name>.py`, linking exact relative paths from SKILL.md.\nRuntime conventions: `read_skill_file` reads UTF-8 text files under `references/` and `assets/`; `run_skill_script` runs `scripts/*.py` (`^scripts/[A-Za-z0-9_./-]+\\.py$`) air-gapped with `ELITEA_SKILL_DIR` (`/workspace/skill`, read-only), `ELITEA_INPUT_DIR` (`/workspace/in`, read-only), and `ELITEA_OUTPUT_DIR` (`/workspace/out`, writable). Non-`.py` files under `scripts/` cannot be run by `run_skill_script` and are not readable by `read_skill_file`.\nAuthoring via `builder_propose`: pass `files` (`[{path, content}]`, <=32 files, <=512 KiB per UTF-8 text file, <=2 MiB total per changeset), and on update optionally `rename_files` (`[{from, to}]`) and `delete_files` (`[path]`, which marks the changeset `destructive: true` for user confirmation). Automated/agent runs must delete skill files via `builder_propose(delete_files=...)` + user confirmation; `delete_elitea_core_skill_file` is restricted to direct human callers. Package ceilings: <=256 files and <=16 MiB total hydrated bytes (enforced atomically inside the draft-version write transaction), path <=256 bytes, no dotfiles or trailing-dot segments, draft versions only (published/embedded return 409), no raw secrets (`{{secret.NAME}}` only).",
		},
		"project_context": {
			Topic:   "project_context",
			Title:   "Project Context",
			Summary: "Singleton per project: content (<=2500 chars), enabled, activation_description (<=300 chars).",
			Body:    "Use entity_type='project_context' without entity_id. Read returns the project context singleton; propose update modifies content/enabled/activation_description.",
		},
		"toolkit": {
			Topic:   "toolkit",
			Title:   "Toolkits & Secret References",
			Summary: "Discover toolkits via builder_find('toolkit'); pass secret values ONLY via {{secret.NAME}}.",
			Body:    "Never pass raw tokens, passwords, or API keys in toolkit settings or headers; propose refuses raw credentials with CREDENTIALS_VIA_FORM.",
		},
		"credentials": {
			Topic:   "credentials",
			Title:   "Credential Safety (#7228)",
			Summary: "CREDENTIALS_VIA_FORM policy",
			Body:    "Raw secret fields (api_key, password, token, secret, authorization, bearer/basic strings) and secret material_in/material_out operations are always refused with CREDENTIALS_VIA_FORM. Use {{secret.NAME}} references created by the user in the UI vault form.",
		},
		"operations": {
			Topic:   "operations",
			Title:   "Advanced Builder Operations",
			Summary: "Discoverable internal operations dispatched through builder_propose(entity_type='operation', op='call', ...).",
			Body:    "Use builder_find(entity_type='operation') to list supported internal operations. Destructive or high-impact operations require explicit user confirmation on the changeset before builder_apply.",
		},
	}
)

// RegisterBuilderRefDoc allows subsequent slices (such as PR 3-D pipeline docs)
// to register or extend topics returned by builder_ref without modifying the catalog schema.
func RegisterBuilderRefDoc(doc BuilderRefDoc) {
	topic := strings.ToLower(strings.TrimSpace(doc.Topic))
	if topic == "" {
		return
	}
	doc.Topic = topic
	builderRefMu.Lock()
	builderRefDocs[topic] = doc
	builderRefMu.Unlock()
}

func lookupBuilderRef(topic string) (BuilderRefDoc, []string, bool) {
	key := strings.ToLower(strings.TrimSpace(topic))
	builderRefMu.RLock()
	defer builderRefMu.RUnlock()
	if doc, ok := builderRefDocs[key]; ok {
		return doc, sortedBuilderRefTopicsLocked(), true
	}
	return BuilderRefDoc{}, sortedBuilderRefTopicsLocked(), false
}

func sortedBuilderRefTopicsLocked() []string {
	topics := make([]string, 0, len(builderRefDocs))
	for k := range builderRefDocs {
		topics = append(topics, k)
	}
	sort.Strings(topics)
	return topics
}
