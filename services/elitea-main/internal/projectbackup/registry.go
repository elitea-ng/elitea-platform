package projectbackup

// The column registry (issue 3920). The archive is built from named columns.
// Every column of every table that a backup reads is listed here, as one that
// goes into the archive (Include) or one that does not (Exclude, with the
// reason). A column that is in neither list fails the registry test, so a
// column that a later migration adds is decided by a person before a backup
// can carry it, and a column that no longer exists fails too.

// TableRule says what a backup does with the columns of one table.
type TableRule struct {
	// Include are the columns the archive may carry. A free text among them
	// still goes through the scrubber.
	Include []string
	// Exclude are the columns the archive never carries, with the reason.
	Exclude map[string]string
}

// TenantTables are the tables of the tenant schema that a backup reads.
// The key is the table name.
var TenantTables = map[string]TableRule{}

// ReadTables are the tenant tables that the backup code reads or counts. Each
// must be in TenantTables: adding a table to the read code without deciding its
// columns fails the registry test.
var ReadTables = []string{
	"applications", "application_versions", "application_variables", "application_version_tag_association", "tags",
	"elitea_tools", "entity_tool_mapping", "entity_skill_mapping", "skills", "skill_versions", "skill_version_files",
	"skill_version_tag_association", "eval_datasets", "eval_dataset_cases", "agent_memory_entries",
	"project_folders", "project_folder_items", "pipeline_schedules", "inbound_webhooks", "agent_heartbeat_settings",
	"pipeline_triggers",
}
