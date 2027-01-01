package projectbackup

import "strings"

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
var TenantTables = map[string]TableRule{
	"applications": rule("name description icon meta", map[string]string{
		"id": "a new id is made on restore", "owner_id": "the person who restores owns what comes back",
		"created_at": "set on restore", "updated_at": "set on restore", "shared_owner_id": "a link to a shared project, not carried",
		"shared_id": "a link to a shared project, not carried", "webhook_secret": "a secret; never carried",
		"key": "an access key of the object; never carried",
	}),
	"application_versions": rule("name status llm_settings instructions conversation_starters welcome_message agent_type meta pipeline_settings soul avatar_pack", map[string]string{
		"id": "a new id is made on restore", "application_id": "a link, made again on restore", "author_id": "the author becomes the person who restores",
		"created_at": "set on restore", "shared_owner_id": "a link to a shared project, not carried", "shared_id": "a link to a shared project, not carried",
	}),
	"application_variables": rule("name value", map[string]string{
		"id": "a new id is made on restore", "application_version_id": "a link, made again on restore",
		"created_at": "set on restore", "updated_at": "set on restore",
	}),
	"application_version_tag_association": rule("", map[string]string{"version_id": "a link, made again on restore", "tag_id": "a link, made again on restore"}),
	"tags":                                rule("name data", map[string]string{"id": "a new id is made on restore", "seq": "an internal order number"}),
	"elitea_tools": rule("name type description settings meta", map[string]string{
		"id": "a new id is made on restore", "owner_id": "the person who restores owns what comes back", "author_id": "the author becomes the person who restores",
		"created_at": "set on restore", "updated_at": "set on restore", "shared_owner_id": "a link to a shared project, not carried",
		"shared_id": "a link to a shared project, not carried", "env_vars": "environment values of a toolkit can hold secrets; never carried",
	}),
	"entity_tool_mapping": rule("entity_type selected_tools keep_ready", map[string]string{
		"id": "a new id is made on restore", "entity_version_id": "a link, made again on restore", "tool_id": "a link, made again on restore",
		"entity_id": "a link, made again on restore", "created_at": "set on restore", "updated_at": "set on restore", "seq": "an internal order number",
	}),
	"entity_skill_mapping": rule("entity_type", map[string]string{
		"id": "a new id is made on restore", "entity_version_id": "a link, made again on restore", "skill_id": "a link, made again on restore",
		"skill_version_id": "a link, made again on restore", "created_at": "set on restore", "updated_at": "set on restore", "seq": "an internal order number",
	}),
	"skills": rule("name description meta", map[string]string{
		"id": "a new id is made on restore", "owner_id": "the person who restores owns what comes back", "author_id": "the author becomes the person who restores",
		"created_at": "set on restore", "shared_owner_id": "a link to a shared project, not carried", "shared_id": "a link to a shared project, not carried",
	}),
	"skill_versions": rule("name instructions meta status frontmatter_json run_settings manifest_sha256", map[string]string{
		"id": "a new id is made on restore", "skill_id": "a link, made again on restore", "author_id": "the author becomes the person who restores",
		"created_at": "set on restore", "parent_version_id": "a link, made again on restore",
	}),
	"skill_version_files": rule("path size_bytes sha256 content_type is_text", map[string]string{
		"id": "a new id is made on restore", "skill_version_id": "a link, made again on restore", "path_lower": "made again from the path",
		"created_at": "set on restore",
	}),
	"skill_version_tag_association": rule("", map[string]string{"version_id": "a link, made again on restore", "tag_id": "a link, made again on restore"}),
	"eval_datasets": rule("name description is_shared", map[string]string{
		"id": "a new id is made on restore", "application_id": "a link, made again on restore", "created_at": "set on restore", "updated_at": "set on restore",
	}),
	"eval_dataset_cases": rule("input variables expected_output source_type order_index excluded expected_path", map[string]string{
		"id": "a new id is made on restore", "dataset_id": "a link, made again on restore", "created_at": "set on restore",
		"updated_at": "set on restore", "seq": "an internal order number",
	}),
	"agent_memory_entries": rule("kind content pinned", map[string]string{
		"id": "a new id is made on restore", "application_id": "a link, made again on restore",
		"subject_user_id": "memory about one person is personal content; only memory for everyone is carried", "status": "restored entries are pending",
		"version": "starts again", "conversation_uuid": "a link to a chat, not carried", "message_id": "a link to a chat, not carried",
		"execution_id": "a link to a run, not carried", "written_by_kind": "set on restore", "written_by_user_id": "the writer becomes the person who restores",
		"created_at": "set on restore", "updated_at": "set on restore", "seq": "an internal order number",
	}),
	"chat_conversations": rule("name is_private instructions author_id created_at updated_at", map[string]string{
		"id": "a new id is made on restore", "meta": "run data and links of a chat; only a restored flag is written", "source": "only chats of the chat page are read; set on restore",
		"folder_id": "a folder of the person; not carried", "attachment_participant_id": "a link, not carried", "sync_at": "set on restore",
	}),
	"chat_participants": rule("entity_name entity_meta meta", map[string]string{
		"id": "a new id is made on restore", "seq": "an internal order number", "kind": "made again from the kind of the participant",
	}),
	"chat_participant_mapping": rule("", map[string]string{
		"id": "an internal number", "conversation_id": "a link, made again on restore", "participant_id": "a link, made again on restore",
		"seq": "an internal order number", "entity_settings": "the choices of a person in one chat; not carried", "created_at": "set on restore", "updated_at": "set on restore",
		"persona":               "a snapshot of an agent soul; not carried",
		"attached_by_discovery": "a mark of Auto-discovery in one chat; not carried",
	}),
	"chat_message_group": rule("author_participant_id sent_to_id reply_to_id addressed_to created_at updated_at visibility", map[string]string{
		"id": "a new id is made on restore", "seq": "an internal order number", "conversation_id": "a link, made again on restore",
		"meta": "run data of a turn; four keys are read by name and no other", "is_streaming": "a restored message never streams",
		"task_id": "a link to a run; not carried", "author_kind": "made again from the author", "cause": "made again from the author",
		"sync_at": "set on restore", "answering_version_id": "a link to an agent version; not carried", "answering_release_id": "a link to an agent release; not carried",
	}),
	"chat_message_items": rule("item_type order_index", map[string]string{
		"id": "a new id is made on restore", "seq": "an internal order number", "meta": "tool and run data of an item; not carried",
		"created_at": "set from the message", "updated_at": "set from the message", "message_group_id": "a link, made again on restore",
	}),
	"chat_messages_text": rule("content", map[string]string{"id": "a new id is made on restore"}),
	"chat_messages_attachment": rule("name", map[string]string{
		"id": "a new id is made on restore", "bucket": "the attachment bucket of the target is used", "attachment_type": "made again from the file name",
		"content": "the text that a model reads; made again from the new path",
	}),
	"chat_messages_canvas": rule("name canvas_type", map[string]string{"id": "a new id is made on restore"}),
	"chat_canvas_versions": rule("code_language canvas_content created_at", map[string]string{
		"id": "a new id is made on restore", "seq": "an internal order number", "canvas_item_id": "a link, made again on restore",
	}),
	"personal_memory_entries": rule("user_id content tags created_at updated_at", map[string]string{
		"id": "a new id is made on restore", "seq": "an internal order number", "source_conversation_uuid": "a link to a chat, not carried",
		"enabled": "restored entries come back switched off",
	}),
	"project_folders": rule("entity_kind name position", map[string]string{
		"id": "a new id is made on restore", "created_by": "the person who restores", "created_at": "set on restore",
		"updated_at": "set on restore", "seq": "an internal order number",
	}),
	"project_folder_items": rule("entity_kind position", map[string]string{
		"entity_id": "a link, made again on restore", "folder_id": "a link, made again on restore", "created_at": "set on restore",
	}),
	"pipeline_schedules": rule("cron timezone user_input", map[string]string{
		"id": "a new id is made on restore", "application_id": "a link, made again on restore", "version_id": "a link, made again on restore",
		"active": "a schedule comes back switched off", "author_id": "the person who restores", "created_at": "set on restore", "updated_at": "set on restore",
		"last_run": "run history", "last_result": "run history", "last_result_detail": "run history", "last_result_at": "run history",
		"last_execution_id": "run history", "mandate_id": "authority; never carried", "target_kind": "only schedules of a pipeline are carried",
		"target_conversation_uuid": "a link to a chat, not carried", "target_prompt": "belongs to a chat target, not carried",
		"target_grant": "authority; never carried", "seq": "an internal order number",
	}),
	"inbound_webhooks": rule("name description application_id version_id target_kind auth_mode provider signature_header event_filter allow_variable_overrides on_approval_required max_in_flight max_per_window max_waiting_approval", map[string]string{
		"id": "a new id is made on restore", "target_conversation_uuid": "a link to a chat, not carried", "target_prompt": "belongs to a chat target, not carried",
		"target_grant": "authority; never carried", "owner_id": "the person who restores", "state": "a webhook comes back paused",
		"suspended_reason": "state of the old webhook", "secret_name": "a secret; never carried", "secret_hash": "a secret; never carried",
		"previous_secret_name": "a secret; never carried", "previous_secret_hash": "a secret; never carried", "previous_valid_until": "a secret; never carried",
		"mandate_id": "authority; never carried", "created_by": "the person who restores", "created_at": "set on restore", "rotated_at": "state of the old webhook",
		"revoked_at": "a revoked webhook is not carried", "revoked_by": "state of the old webhook", "suspended_at": "state of the old webhook",
		"last_used_at": "run history", "last_execution_id": "run history", "pending_owner_id": "authority; never carried",
		"owner_change_requested_by": "authority; never carried", "owner_change_requested_at": "authority; never carried",
		"owner_change_previous_state": "authority; never carried", "keys_for_secret_life": "the grant of run-without-asking; never carried",
	}),
	"agent_heartbeat_settings": rule("application_id", map[string]string{
		"enabled": "a heartbeat comes back switched off", "owner_user_id": "the person who restores", "mandate_id": "authority; never carried",
		"home_conversation_uuid": "a link to a chat, not carried", "release_id": "a link, not carried", "cursor_at": "run history",
		"next_wake_at": "run history", "last_wake_at": "run history", "paused_until": "state of the old heartbeat", "last_skip_reason": "run history",
		"updated_by": "the person who restores", "created_at": "set on restore", "updated_at": "set on restore",
	}),
	"eval_runs": rule("application_id status trigger_type started_at finished_at headline_score progress_done progress_total error", map[string]string{
		"id": "a new id is made on restore", "seq": "an internal order number", "resume_count": "a run is never resumed; run history only", "dataset_id": "only the name of the dataset is carried",
		"application_version_id": "a link, not carried", "created_by": "the person who restores", "execution_mode": "run history only",
		"snapshot": "a copy of the settings of the run, not carried", "created_at": "set on restore", "heartbeat_at": "a running run is never carried",
		"limit_reached": "run history only", "limit_unchecked": "run history only",
	}),
	"configuration": rule("elitea_title label type section data meta status_ok", map[string]string{
		"id": "a new id is made on restore", "project_id": "the target project", "shared": "a credential that the project shares out is not carried",
		"status_logs": "the log of the last check", "source": "set on restore", "author_id": "the person who restores",
		"created_at": "set on restore", "updated_at": "set on restore", "seq": "an internal order number",
	}),
	"eval_dimensions": rule("name description tier allowed_engines scale_type scale_min scale_max polarity default_weight default_target default_target_operator code return_contract path_rule", map[string]string{
		"id": "a new id is made on restore", "application_id": "a link to one agent; only dimensions of the project are carried",
		"created_at": "set on restore", "updated_at": "set on restore",
	}),
	"eval_suites": rule("name description token_limit_per_case cost_limit_per_case token_limit_per_run cost_limit_per_run on_run_limit execution_mode step_limit_per_case time_limit_per_case_seconds store_tool_outputs dimension_overrides", map[string]string{
		"id": "a new id is made on restore", "excluded_case_ids": "the cases get new ids, so the list is not carried (shown to the person)",
		"created_at": "set on restore", "updated_at": "set on restore",
	}),
	"project_proactivity_settings": rule("proactive_agents_enabled", map[string]string{
		"id": "a single row", "updated_by": "the person who restores", "updated_at": "set on restore",
	}),
	"inbound_webhook_project_settings": rule("webhook_grants", map[string]string{
		"singleton": "a single row", "updated_by": "the person who restores", "updated_at": "set on restore",
	}),
	"pipeline_triggers": rule("", map[string]string{
		"id": "triggers are not carried: a token cannot be carried", "application_id": "counted only", "version_id": "counted only",
		"token_id": "a token; never carried", "token_hash": "a token; never carried", "secret_name": "a secret; never carried",
		"created_by": "counted only", "created_at": "counted only", "rotated_at": "counted only", "revoked_at": "counted only",
		"revoked_by": "counted only", "last_used_at": "counted only", "auth_mode": "counted only", "signature_header": "counted only",
		"provider": "counted only", "target_kind": "counted only", "event_filter": "counted only", "allow_variable_overrides": "counted only",
		"mandate_id": "authority; never carried", "target_conversation_uuid": "counted only", "target_prompt": "counted only",
		"target_grant": "authority; never carried", "last_execution_id": "run history", "seq": "counted only",
	}),
}

// rule builds a TableRule from a list of included columns separated by spaces.
func rule(include string, exclude map[string]string) TableRule {
	return TableRule{Include: strings.Fields(include), Exclude: exclude}
}

// ReadTables are the tenant tables that the backup code reads or counts. Each
// must be in TenantTables: adding a table to the read code without deciding its
// columns fails the registry test.
var ReadTables = []string{
	"applications", "application_versions", "application_variables", "application_version_tag_association", "tags",
	"elitea_tools", "entity_tool_mapping", "entity_skill_mapping", "skills", "skill_versions", "skill_version_files",
	"skill_version_tag_association", "eval_datasets", "eval_dataset_cases", "agent_memory_entries",
	"project_folders", "project_folder_items", "pipeline_schedules", "inbound_webhooks", "agent_heartbeat_settings",
	"pipeline_triggers", "eval_runs", "configuration", "eval_dimensions", "eval_suites",
	"project_proactivity_settings", "inbound_webhook_project_settings",
	"chat_conversations", "chat_participants", "chat_participant_mapping", "chat_message_group", "chat_message_items",
	"chat_messages_text", "chat_messages_attachment", "chat_messages_canvas", "chat_canvas_versions", "personal_memory_entries",
}
