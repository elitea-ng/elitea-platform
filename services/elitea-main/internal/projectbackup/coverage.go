package projectbackup

// The coverage list (issue 3920). EVERY table that holds data of a project is
// listed here once, with what a backup does with it:
//
//   - backed up: the table is in TenantTables (the columns are reviewed there)
//     or in BackedUpOther (a table that a category reads without a column list);
//   - left out on purpose: LeftOut gives the reason, which the person reads in the
//     details of a backup and in the preview, with the count of this project;
//   - derived or technical: Technical gives the reason; nothing of a person's
//     work is lost, so it is not shown.
//
// A table that is in none of the three fails the test of the catalogue, so a
// table that a later migration adds is decided by a person before it can be
// silently missing from a backup.

// BackedUpOther are tables that a category writes or reads and that have no
// column list in TenantTables. The value is the category.
var BackedUpOther = map[string]string{
	"restored_run_history": "run_history",
}

// SharedBackedUp are shared tables that a category reads. The key is
// "schema.table".
var SharedBackedUp = map[string]string{
	"public.pipeline_runs":                "run_history",
	"public.auth_core__project_user_role": "members",
}

// LeftOutTable is a table that a backup does not carry on purpose.
type LeftOutTable struct {
	// Reason is shown to the person, in simple English. The same text is in the docs.
	Reason string
	// Where is the SQL condition (after WHERE) that counts what the project loses.
	// It is empty when every row of the table counts.
	Where string
}

func out(reason string) LeftOutTable { return LeftOutTable{Reason: reason} }

// LeftOut is the list of tables that a backup leaves out on purpose. The reason
// is shown to the person with the count of this project.
var LeftOut = map[string]LeftOutTable{
	"builder_changesets":                out("Open proposals of the agent builder are working drafts. Ask the builder again."),
	"pipeline_draft_sessions":           out("Unsaved drafts of the pipeline editor are not carried."),
	"chat_conversation_folders":         out("Chat folders are set by each person for their own view."),
	"chat_conversation_archives":        out("The archive marks of chats are set by each person."),
	"chat_message_feedback":             out("Likes and feedback on chat messages are not carried."),
	"chat_message_trace_step":           out("The trace of tool calls in a chat is run data."),
	"chat_message_subagent_lanes":       out("The lanes of sub-agents in a chat are run data."),
	"chat_message_context_views":        out("The context views of chat turns are run data."),
	"chat_message_context_view_frames":  out("The context views of chat turns are run data."),
	"chat_messages_context":             out("The context of chat turns is run data."),
	"conversation_skills":               out("The skills that a person picked in one chat are not carried."),
	"conversation_skill_settings":       out("The skill choices of one chat are not carried."),
	"conversation_discovery_clearances": out("What a person allowed in one chat is authority. A backup never carries it."),
	"agent_memory_subject_optouts":      out("The choice of a person not to be remembered is personal and is not carried."),
	"delegation_grants":                 out("Delegation grants are authority. A backup never carries authority."),
	"inbound_webhook_grants":            out("Grants that let a webhook run without asking are authority. A backup never carries them."),
	"inbound_webhook_deliveries":        out("The log of received webhook calls is history."),
	"pipeline_trigger_deliveries":       out("The log of trigger calls is history."),
	"index_schedule_mandates":           out("The authority of an index schedule is never carried."),
	"eval_case_runs":                    out("The results of single evaluation cases are not carried. The run history holds the summary of a run."),
	"eval_results":                      out("The detailed results of evaluation runs are not carried."),
	"eval_human_scores":                 out("Human scores of evaluation results are not carried."),
	"monitoring_runs":                   out("Monitoring runs are run data."),
	"monitoring_analyses":               out("Monitoring analyses are run data."),
	"monitoring_turn_results":           out("Monitoring results are run data."),
	"project_entity_pins":               out("Pins of agents and skills in the project list are set by each person."),
	"skill_trust":                       out("The trust given to a skill is authority. A backup never carries it."),
	"social_feedbacks":                  out("Feedback on shared items is not carried."),
	"social_likes":                      out("Likes on shared items are not carried."),
	"social_pins":                       out("Pins on shared items are not carried."),
}

// Technical are tables that hold nothing of a person's work: indexes, caches,
// counters, queues, internal order numbers and the journal of the platform.
var Technical = map[string]string{
	"agent_memory_entry_versions":         "The versions of memory entries. Restored entries start again.",
	"agent_memory_orphans":                "Bookkeeping of memory whose agent was deleted.",
	"chat_canvas_version_authors":         "The authors of canvas versions. The person who restores becomes the author.",
	"chat_conversation_read_settings":     "The read marks of a person in a chat.",
	"chat_conversation_reads":             "The read marks of a person in a chat.",
	"chat_selected_conversations":         "The chat that a person had open.",
	"chat_sync_tombstones":                "Bookkeeping of the sync of chats.",
	"conversation_discovery_asks":         "The questions of a chat turn. Their answers are left out.",
	"configuration_revisions":             "The history of the saved credentials, which are left out.",
	"configuration_validation_projection": "A cache of the checks of saved credentials.",
	"delegation_drift_notices":            "Notices about delegation grants, which are left out.",
	"delegation_migration_runs":           "Bookkeeping of an internal migration.",
	"inbound_webhook_grant_usage":         "The use counter of webhook grants, which are left out.",
	"index_meta":                          "Search indexes are made again from the source. The restore lists the toolkits that need an index run.",
	"skill_file_content_refs":             "The reference count of stored skill files. It is made again on restore.",
}

// SharedLeftOut: left-out tables of the shared schemas that carry a project id.
// The key is "schema.table". The count reads the column project_guid or
// project_id of the table.
var SharedLeftOut = map[string]LeftOutTable{
	"centry.audit_events":                       out("Audit records are never carried."),
	"centry.connector_requests":                 out("Requests to connect an outside service are not carried."),
	"centry.notifications":                      out("Notifications of people are not carried."),
	"centry.project_group_association":          out("Which groups see the project is access, not content. Set it again."),
	"centry.project_quota":                      out("The limits of the project are set by an administrator."),
	"centry.schedule":                           out("Old schedules of the platform are not carried."),
	"centry.social_feedbacks":                   out("Feedback on shared items is not carried."),
	"centry.social_pins":                        out("Pins on shared items are not carried."),
	"centry.statistic":                          out("Usage statistics are not carried."),
	"centry.toolkit_type_project_grant":         out("Which toolkit types the project may use is set by an administrator."),
	"public.auth_core__project_role":            out("Custom project roles are not carried. Members come back with the roles that exist in the target."),
	"public.auth_core__project_role_permission": out("The permissions of custom project roles are not carried."),
	"public.webhooks":                           out("Old webhooks of the platform are not carried."),
}

// SharedTechnical: technical tables of the shared schemas that carry a project id.
var SharedTechnical = map[string]string{
	"centry.agent_memory_vector_journal": "The journal of the memory index.",
	"centry.agent_memory_vector_models":  "The models of the memory index.",
	"centry.moderation_state":            "Bookkeeping of the moderation of shared items.",
	"centry.project_backup_archives":     "The backups themselves.",
	"centry.project_backup_jobs":         "The backups themselves.",
	"centry.project_deletions":           "The journal of deleted projects.",
	"centry.toolkit_deletions":           "The journal of deleted toolkits.",
	"public.webhook_deliveries":          "The log of old webhooks.",
}

// Reasons of the left-out lines that depend on what a backup carries.
const (
	// ReasonCredentialNames is the line for saved credentials in a backup that
	// does not carry passwords and keys.
	ReasonCredentialNames = "Only the names are in this backup. Choose Passwords and keys to include the credentials with their values."
	// ReasonSharedCredentials is the line for credentials that the project shares out.
	ReasonSharedCredentials = "Credentials that this project shares with others are not carried. Credentials that other projects or the platform share with it are not in the project, so they are listed by name to connect again."
	// ReasonSignInTokens is the line for sign-in tokens cut out of credentials.
	ReasonSignInTokens = "Sign-in tokens of a person are never carried. The person signs in again."
)

// ConditionalLeftOut are tables that a backup carries when Passwords and keys
// is chosen and leaves out otherwise. They are also in TenantTables.
var ConditionalLeftOut = map[string]string{
	"configuration": ReasonCredentialNames,
}

// PartlyLeftOut are lines for tables that a backup carries in part. The key is a
// name for the part that is left out; it is not a table.
var PartlyLeftOut = map[string]string{
	"configuration_settings":      "Project settings that are kept with the saved credentials (egress list, execution settings, environment, prompts) are not carried. Set them again.",
	"eval_dimensions_not_project": "Evaluation dimensions that belong to one agent or to the platform catalogue are not carried.",
	"eval_suite_excluded_cases":   "The cases that an evaluation suite leaves out are not carried, because the cases get new ids. Choose them again.",
}
