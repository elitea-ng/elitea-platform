package mcp

import (
	"sort"
	"strings"
	"sync"
)

const internalBuilderCategory = "elitea_core/builder"

type internalBuilderOperation string

const (
	internalBuilderFind    internalBuilderOperation = "find"
	internalBuilderRead    internalBuilderOperation = "read"
	internalBuilderPropose internalBuilderOperation = "propose"
	internalBuilderApply   internalBuilderOperation = "apply"
	internalBuilderRef     internalBuilderOperation = "ref"
)

const maxBuilderFindLimit = 10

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
	id := func(description string) map[string]any { return intProperty(description) }
	entityTypeProp := enumProperty(
		"Entity type to inspect or modify.",
		builderEntityTypes...,
	)
	opProp := enumProperty("Proposed mutation kind.", "create", "update", "delete", "call")

	tools := []Tool{
		{
			Name:                     "builder_find",
			Description:              "Find compact candidates in the current project across agents, pipelines, skills, project context, toolkits, models, configurations, or advanced builder operations (limit <= 10). Includes a one-time session playbook.",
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
			Description:              "Read the normalized redacted flat state and SHA-256 revision of one entity before proposing changes.",
			permission:               "models.applications.application.details",
			internalBuilderOperation: internalBuilderRead,
			InputSchema: objectSchema(map[string]any{
				"project_id":   id("Current project ID. The server verifies this value."),
				"entity_type":  entityTypeProp,
				"entity_id":    id("Entity ID (omit for project_context or operation)."),
				"version_id":   id("Optional version ID for agent, pipeline, or skill."),
				"operation_id": boundedStringProperty("Operation name when entity_type is operation.", 1, 128),
			}, "project_id", "entity_type"),
		},
		{
			Name:                     "builder_propose",
			Description:              "Validate changes (limits, pipeline limits, composition cycles, optimistic lock, no raw secrets) and stage an idempotent, 30-minute changeset ready for builder_apply.",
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
				"topic":      boundedStringProperty("Reference topic (e.g. overview, agent, pipeline, skill, project_context, toolkit, credentials, operations).", 1, 128),
			}, "project_id", "topic"),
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
			Title:   "Skill Schema & Versioning",
			Summary: "Required on create: name (lowercase slug), description, instructions.",
			Body:    "Skills use slug names (`[a-z0-9-]+`), description, instructions, tags, meta, and run_settings.",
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
