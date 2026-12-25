package mcp

// The internal application builder is a fixed, Main-owned MCP category.
//
// The current Python platform marks individual REST operations with
// `mcp_tool=True`. The Go OpenAPI document has no equivalent marker, so this
// list is intentionally explicit. Do not derive it from every applications
// route: that would publish delete, publish, and execution operations that the
// current platform deliberately keeps out of this category.

import "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agenttype"

const internalApplicationsCategory = "elitea_core/applications"

// maxInternalVersionToolLinks bounds the toolkits one version update may link.
const maxInternalVersionToolLinks = 32

// toolLinkPermission is what the REST route that links a toolkit to a version
// (PATCH /tools/{id}) requires. A version update that carries `tools` needs it
// as well as the update permission.
const toolLinkPermission = "models.applications.tool.patch"

type internalApplicationOperation string

const (
	internalListApplications    internalApplicationOperation = "list_applications"
	internalCreateApplication   internalApplicationOperation = "create_application"
	internalGetApplication      internalApplicationOperation = "get_application"
	internalCreateVersion       internalApplicationOperation = "create_version"
	internalGetVersion          internalApplicationOperation = "get_version"
	internalUpdateVersion       internalApplicationOperation = "update_version"
	internalPatchInstructions   internalApplicationOperation = "patch_instructions"
	internalUpdateAgentRelation internalApplicationOperation = "update_application_relation"
)

type internalApplicationToolDefinition struct {
	name        string
	description string
	permission  string
	operation   internalApplicationOperation
	schema      map[string]any
}

var internalApplicationToolDefinitions = []internalApplicationToolDefinition{
	{
		name: "get_elitea_core_applications",
		description: "List agents in the current project. Set agents_type to pipeline to list pipelines. " +
			"Filter by text, tags, author, status, IDs, likes, or trend dates. Omit agents_type for all applications.",
		permission: "models.applications.applications.list",
		operation:  internalListApplications,
		schema: objectSchema(map[string]any{
			"project_id":         guidProperty("Current project ID. The server verifies this value."),
			"query":              stringProperty("Optional name search."),
			"agents_type":        enumProperty("Optional application type filter. Omit for all.", "all", "classic", "pipeline"),
			"limit":              integerRangeProperty("Maximum results.", 1, 100),
			"offset":             integerRangeProperty("Pagination offset.", 0, 100000),
			"tags":               boundedStringProperty("Comma-separated tag names or IDs. Every tag must match.", 0, 12800),
			"author_id":          integerRangeProperty("Match an author of any version.", 1, 2147483647),
			"statuses":           boundedStringProperty("Comma-separated version statuses. Any listed status can match.", 0, 2079),
			"ids":                boundedStringProperty("Comma-separated application IDs, at most 100. Pagination still applies.", 1, 3699),
			"my_liked":           map[string]any{"type": "boolean", "description": "Only applications liked by the authenticated user."},
			"without_tags":       map[string]any{"type": "boolean", "description": "Only applications with no tags on any version."},
			"trend_start_period": stringProperty("Start of the like period, ISO timestamp."),
			"trend_end_period":   stringProperty("End of the like period, ISO timestamp. Defaults to current time."),
			"sort_by":            enumProperty("Sort field.", "created_at", "updated_at", "name", "id", "author", "authors", "likes"),
			"sort_order":         enumProperty("Sort direction.", "asc", "desc"),
		}, "project_id"),
	},
	{
		name:        "post_elitea_core_applications",
		description: "Create an agent or pipeline and its initial base version in the current project.",
		permission:  "models.applications.applications.create",
		operation:   internalCreateApplication,
		schema: objectSchema(map[string]any{
			"project_id":  guidProperty("Current project ID. The server verifies this value."),
			"name":        stringProperty("Application name."),
			"description": stringProperty("Application description."),
			"type":        stringProperty("Application type."),
			"icon":        stringProperty("Optional icon."),
			"versions": map[string]any{
				"type": "array", "minItems": 1, "maxItems": 1,
				"items": versionWriteSchema(true),
			},
		}, "project_id", "name", "versions"),
	},
	{
		name: "get_elitea_core_application",
		description: "Read one agent or pipeline with its active version. If version_name is supplied, " +
			"read that named version.",
		permission: "models.applications.application.details",
		operation:  internalGetApplication,
		schema: objectSchema(map[string]any{
			"project_id":     guidProperty("Current project ID. The server verifies this value."),
			"application_id": guidProperty("Application ID."),
			"version_name":   stringProperty("Optional version name."),
		}, "project_id", "application_id"),
	},
	{
		name:        "post_elitea_core_versions",
		description: "Create a new draft version of an existing agent or pipeline.",
		permission:  "models.applications.versions.create",
		operation:   internalCreateVersion,
		schema: mergeObjectSchema(versionWriteSchema(true), map[string]any{
			"project_id":     guidProperty("Current project ID. The server verifies this value."),
			"application_id": guidProperty("Application ID."),
			"copy_skills_from_version_id": guidProperty(
				"Optional source version in the same application. Copy its exact skill bindings. A missing or foreign source is ignored."),
		}, "project_id", "application_id", "name"),
	},
	{
		name:        "get_elitea_core_version",
		description: "Read the complete configuration of one application version, including its instructions hash.",
		permission:  "models.applications.version.details",
		operation:   internalGetVersion,
		schema:      applicationVersionIdentitySchema(),
	},
	{
		name: "put_elitea_core_version",
		description: "Update non-instruction settings of one draft version. The operation creates a full " +
			"backup version first. Use the instruction-patch tool for prompt or pipeline YAML changes. " +
			"`tools` ADDS toolkits to the version (it never removes one): each entry links one toolkit of this project, " +
			"and a given selected_tools replaces the selection of that toolkit only. To remove a toolkit, call patch_elitea_core_tool with has_relation false.",
		permission: "models.applications.version.update",
		operation:  internalUpdateVersion,
		schema: mergeObjectSchema(versionWriteSchema(false), map[string]any{
			"project_id":     guidProperty("Current project ID. The server verifies this value."),
			"application_id": guidProperty("Application ID."),
			"version_id":     guidProperty("Version ID."),
			"tools": map[string]any{
				"type": "array", "maxItems": maxInternalVersionToolLinks,
				"description": "Toolkits to link to this version. Adds; never removes. The caller also needs the right to link toolkits.",
				"items": objectSchema(map[string]any{
					"toolkit_id":     guidProperty("Toolkit ID in this project."),
					"selected_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 1}},
				}, "toolkit_id"),
			},
		}, "project_id", "application_id", "version_id"),
	},
	{
		name: "post_elitea_core_version_instruction_patch",
		description: "Atomically create a full backup and patch instructions with optimistic concurrency. " +
			"Read the version immediately before this call and copy instructions_sha256.",
		permission: "models.applications.version.update",
		operation:  internalPatchInstructions,
		schema: mergeObjectSchema(applicationVersionIdentitySchema(), map[string]any{
			"expected_instructions_sha256": map[string]any{
				"type": "string", "minLength": 64, "maxLength": 64, "pattern": "^[0-9a-fA-F]{64}$",
			},
			"old_text":    stringProperty("Text that must occur exactly once unless replace_all is true."),
			"replacement": stringProperty("Replacement instructions or replacement fragment."),
			"replace_all": map[string]any{"type": "boolean", "default": false},
		}, "project_id", "application_id", "version_id", "expected_instructions_sha256", "replacement"),
	},
	{
		name:        "patch_elitea_core_application_relation",
		description: "Link or unlink a child agent version as a tool of a parent agent version.",
		permission:  "models.applications.application_relation.patch",
		operation:   internalUpdateAgentRelation,
		schema: objectSchema(map[string]any{
			"project_id":        guidProperty("Current project ID. The server verifies this value."),
			"application_id":    guidProperty("Child application ID."),
			"version_id":        guidProperty("Child version ID."),
			"entity_id":         guidProperty("Parent application ID."),
			"entity_version_id": guidProperty("Parent version ID."),
			"has_relation":      map[string]any{"type": "boolean"},
		}, "project_id", "application_id", "version_id", "entity_id", "entity_version_id", "has_relation"),
	},
}

// internalApplicationBuilderTools are the two authoring tools of v1 that the
// applications category lists under their v1 names. They run the builder
// category's own executors (same permission, same validation), so there is one
// path to the pipeline reference and one to the validator.
func internalApplicationBuilderTools() []Tool {
	return []Tool{
		{
			Name: "get_elitea_core_builder_reference",
			Description: "Pipeline authoring reference: node types, required fields, wiring and patterns. " +
				"Load it before writing pipeline YAML. It serves the pipeline topics only: overview (default), state_and_mappings, node:<type> and example:etl. For agent, skill or toolkit notes use builder_ref of the builder category.",
			permission:               "models.applications.applications.list",
			internalBuilderOperation: internalBuilderReferenceAlias,
			InputSchema: objectSchema(map[string]any{
				"project_id": guidProperty("Current project ID. The server verifies this value."),
				"topic":      boundedStringProperty("Reference topic. Default overview.", 1, 128),
			}, "project_id"),
		},
		{
			Name: "post_elitea_core_validate_pipeline",
			Description: "Check pipeline YAML before a save. Returns the errors and warnings for each node and field. " +
				"Send exactly one of yaml or draft_id.",
			permission:               "models.applications.application.details",
			internalBuilderOperation: internalBuilderValidatePipelineYAML,
			InputSchema: objectSchema(map[string]any{
				"project_id": guidProperty("Current project ID. The server verifies this value."),
				"draft_id":   boundedStringProperty("Draft session UUID to validate.", 32, 64),
				"yaml":       boundedStringProperty("Raw pipeline YAML string (mutually exclusive with draft_id).", 1, 512*1024),
			}, "project_id"),
		},
	}
}

func internalApplicationTools() []Tool {
	tools := make([]Tool, 0, len(internalApplicationToolDefinitions)+2)
	for _, definition := range internalApplicationToolDefinitions {
		tools = append(tools, Tool{
			Name:                         definition.name,
			Description:                  definition.description,
			InputSchema:                  definition.schema,
			internalApplicationOperation: definition.operation,
			permission:                   definition.permission,
		})
	}
	return append(tools, internalApplicationBuilderTools()...)
}

func objectSchema(properties map[string]any, required ...string) map[string]any {
	schema := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func mergeObjectSchema(base map[string]any, additions map[string]any, required ...string) map[string]any {
	properties := make(map[string]any)
	if current, ok := base["properties"].(map[string]any); ok {
		for name, property := range current {
			properties[name] = property
		}
	}
	for name, property := range additions {
		properties[name] = property
	}
	return objectSchema(properties, required...)
}

func applicationVersionIdentitySchema() map[string]any {
	return objectSchema(map[string]any{
		"project_id":     guidProperty("Current project ID. The server verifies this value."),
		"application_id": guidProperty("Application ID."),
		"version_id":     guidProperty("Version ID."),
	}, "project_id", "application_id", "version_id")
}

func versionWriteSchema(includeInstructions bool) map[string]any {
	properties := map[string]any{
		"name": stringProperty("Version name."),
		"agent_type": enumProperty("Agent type. Omit it for a plain agent; `pipeline` makes a pipeline.",
			agenttype.Allowed()...),
		"welcome_message":       stringProperty("Optional welcome message."),
		"llm_settings":          map[string]any{"type": "object", "additionalProperties": true},
		"conversation_starters": map[string]any{"type": "array", "maxItems": 4, "items": map[string]any{"type": "string"}},
		"variables":             map[string]any{"type": "array", "items": namedValueSchema()},
		"tags":                  map[string]any{"type": "array", "items": versionTagSchema()},
		"meta":                  map[string]any{"type": "object", "additionalProperties": true},
		"pipeline_settings":     map[string]any{"type": "object", "additionalProperties": true},
		"notes":                 map[string]any{"type": "string", "maxLength": 1000},
	}
	if includeInstructions {
		properties["instructions"] = stringProperty("Agent prompt or pipeline YAML.")
	}
	return objectSchema(properties)
}

func versionTagSchema() map[string]any {
	return objectSchema(map[string]any{
		"id":   intProperty("Existing tag ID. The server resolves tags by name."),
		"name": stringProperty("Tag name."),
		"data": map[string]any{"type": "object", "description": "Optional JSON tag metadata."},
	}, "name")
}

func namedValueSchema() map[string]any {
	return objectSchema(map[string]any{
		"name":  stringProperty("Name."),
		"value": stringProperty("Value."),
	}, "name", "value")
}

func stringProperty(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func intProperty(description string) map[string]any {
	return map[string]any{"type": "integer", "minimum": 1, "description": description}
}

// guidPattern is the canonical text of an id: lower case, 36 characters. The
// server answers a number or any other text as an unknown id, but the schema
// tells a client what an id looks like.
const guidPattern = "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"

func guidProperty(description string) map[string]any {
	return map[string]any{"type": "string", "pattern": guidPattern, "minLength": 36, "maxLength": 36, "description": description}
}

func integerMinProperty(description string, minimum int) map[string]any {
	return map[string]any{"type": "integer", "minimum": minimum, "description": description}
}

func integerRangeProperty(description string, minimum, maximum int) map[string]any {
	return map[string]any{"type": "integer", "minimum": minimum, "maximum": maximum, "description": description}
}

func enumProperty(description string, values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values, "description": description}
}
