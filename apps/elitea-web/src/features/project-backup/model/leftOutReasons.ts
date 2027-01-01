/**
 * Why a backup leaves a type out (issue 3920). The server sends the type and a
 * reason in plain English; the reasons are a closed list, so each type has its
 * own text here, in every language. A type this build does not know keeps the
 * server's text. A test reads the table of the docs page, which a server test
 * keeps equal to the server's list, so a new type fails until it has a text.
 */
import { t } from '@/shared/i18n';

const REASONS: Readonly<Record<string, () => string>> = {
  'agent_memory_subject_optouts': () => t('projectBackup.leftOut.reason.agent_memory_subject_optouts', 'The choice of a person not to be remembered is personal and is not carried.'),
  'builder_changesets': () => t('projectBackup.leftOut.reason.builder_changesets', 'Open proposals of the agent builder are working drafts. Ask the builder again.'),
  'centry.audit_events': () => t('projectBackup.leftOut.reason.centry_audit_events', 'Audit records are never carried.'),
  'centry.connector_requests': () => t('projectBackup.leftOut.reason.centry_connector_requests', 'Requests to connect an outside service are not carried.'),
  'centry.notifications': () => t('projectBackup.leftOut.reason.centry_notifications', 'Notifications of people are not carried.'),
  'centry.project_group_association': () => t('projectBackup.leftOut.reason.centry_project_group_association', 'Which groups see the project is access, not content. Set it again.'),
  'centry.project_quota': () => t('projectBackup.leftOut.reason.centry_project_quota', 'The limits of the project are set by an administrator.'),
  'centry.schedule': () => t('projectBackup.leftOut.reason.centry_schedule', 'Old schedules of the platform are not carried.'),
  'centry.social_feedbacks': () => t('projectBackup.leftOut.reason.centry_social_feedbacks', 'Feedback on shared items is not carried.'),
  'centry.social_pins': () => t('projectBackup.leftOut.reason.centry_social_pins', 'Pins on shared items are not carried.'),
  'centry.statistic': () => t('projectBackup.leftOut.reason.centry_statistic', 'Usage statistics are not carried.'),
  'centry.toolkit_type_project_grant': () => t('projectBackup.leftOut.reason.centry_toolkit_type_project_grant', 'Which toolkit types the project may use is set by an administrator.'),
  'chat_conversation_archives': () => t('projectBackup.leftOut.reason.chat_conversation_archives', 'The archive marks of chats are set by each person.'),
  'chat_conversation_folders': () => t('projectBackup.leftOut.reason.chat_conversation_folders', 'Chat folders are set by each person for their own view.'),
  'chat_message_context_view_frames': () => t('projectBackup.leftOut.reason.chat_message_context_view_frames', 'The context views of chat turns are run data.'),
  'chat_message_context_views': () => t('projectBackup.leftOut.reason.chat_message_context_views', 'The context views of chat turns are run data.'),
  'chat_message_feedback': () => t('projectBackup.leftOut.reason.chat_message_feedback', 'Likes and feedback on chat messages are not carried.'),
  'chat_message_subagent_lanes': () => t('projectBackup.leftOut.reason.chat_message_subagent_lanes', 'The lanes of sub-agents in a chat are run data.'),
  'chat_message_trace_step': () => t('projectBackup.leftOut.reason.chat_message_trace_step', 'The trace of tool calls in a chat is run data.'),
  'chat_messages_context': () => t('projectBackup.leftOut.reason.chat_messages_context', 'The context of chat turns is run data.'),
  'configuration': () => t('projectBackup.leftOut.reason.configuration', 'Only the names are in this backup. Choose Passwords and keys to include the credentials with their values.'),
  'configuration_settings': () => t('projectBackup.leftOut.reason.configuration_settings', 'Project settings that are kept with the saved credentials (egress list, execution settings, environment, prompts) are not carried. Set them again.'),
  'conversation_discovery_clearances': () => t('projectBackup.leftOut.reason.conversation_discovery_clearances', 'What a person allowed in one chat is authority. A backup never carries it.'),
  'conversation_skill_settings': () => t('projectBackup.leftOut.reason.conversation_skill_settings', 'The skill choices of one chat are not carried.'),
  'conversation_skills': () => t('projectBackup.leftOut.reason.conversation_skills', 'The skills that a person picked in one chat are not carried.'),
  'delegation_grants': () => t('projectBackup.leftOut.reason.delegation_grants', 'Delegation grants are authority. A backup never carries authority.'),
  'eval_case_runs': () => t('projectBackup.leftOut.reason.eval_case_runs', 'The results of single evaluation cases are not carried. The run history holds the summary of a run.'),
  'eval_dimensions_not_project': () => t('projectBackup.leftOut.reason.eval_dimensions_not_project', 'Evaluation dimensions that belong to one agent or to the platform catalogue are not carried.'),
  'eval_human_scores': () => t('projectBackup.leftOut.reason.eval_human_scores', 'Human scores of evaluation results are not carried.'),
  'eval_results': () => t('projectBackup.leftOut.reason.eval_results', 'The detailed results of evaluation runs are not carried.'),
  'eval_suite_excluded_cases': () => t('projectBackup.leftOut.reason.eval_suite_excluded_cases', 'The cases that an evaluation suite leaves out are not carried, because the cases get new ids. Choose them again.'),
  'inbound_webhook_deliveries': () => t('projectBackup.leftOut.reason.inbound_webhook_deliveries', 'The log of received webhook calls is history.'),
  'inbound_webhook_grants': () => t('projectBackup.leftOut.reason.inbound_webhook_grants', 'Grants that let a webhook run without asking are authority. A backup never carries them.'),
  'index_schedule_mandates': () => t('projectBackup.leftOut.reason.index_schedule_mandates', 'The authority of an index schedule is never carried.'),
  'monitoring_analyses': () => t('projectBackup.leftOut.reason.monitoring_analyses', 'Monitoring analyses are run data.'),
  'monitoring_runs': () => t('projectBackup.leftOut.reason.monitoring_runs', 'Monitoring runs are run data.'),
  'monitoring_turn_results': () => t('projectBackup.leftOut.reason.monitoring_turn_results', 'Monitoring results are run data.'),
  'pipeline_draft_sessions': () => t('projectBackup.leftOut.reason.pipeline_draft_sessions', 'Unsaved drafts of the pipeline editor are not carried.'),
  'pipeline_trigger_deliveries': () => t('projectBackup.leftOut.reason.pipeline_trigger_deliveries', 'The log of trigger calls is history.'),
  'project_entity_pins': () => t('projectBackup.leftOut.reason.project_entity_pins', 'Pins of agents and skills in the project list are set by each person.'),
  'public.auth_core__project_role': () => t('projectBackup.leftOut.reason.public_auth_core__project_role', 'Custom project roles are not carried. Members come back with the roles that exist in the target.'),
  'public.auth_core__project_role_permission': () => t('projectBackup.leftOut.reason.public_auth_core__project_role_permission', 'The permissions of custom project roles are not carried.'),
  'public.webhooks': () => t('projectBackup.leftOut.reason.public_webhooks', 'Old webhooks of the platform are not carried.'),
  'shared_credentials': () => t('projectBackup.leftOut.reason.shared_credentials', 'Credentials that this project shares with others are not carried. Credentials that other projects or the platform share with it are not in the project, so they are listed by name to connect again.'),
  'sign_in_tokens': () => t('projectBackup.leftOut.reason.sign_in_tokens', 'Sign-in tokens of a person are never carried. The person signs in again.'),
  'skill_trust': () => t('projectBackup.leftOut.reason.skill_trust', 'The trust given to a skill is authority. A backup never carries it.'),
  'social_feedbacks': () => t('projectBackup.leftOut.reason.social_feedbacks', 'Feedback on shared items is not carried.'),
  'social_likes': () => t('projectBackup.leftOut.reason.social_likes', 'Likes on shared items are not carried.'),
  'social_pins': () => t('projectBackup.leftOut.reason.social_pins', 'Pins on shared items are not carried.'),
};

const CODE_PREFIX = 'left_out_';

/**
 * The reason of a left-out line, in the language of the page. The server's stable
 * `code` (`left_out_<type>`) names it; a line without a code is read by its type.
 * Undefined for a line this build does not know: the server's text is shown then.
 */
export function leftOutReasonText(line: { readonly type: string; readonly code?: string | null | undefined }): string | undefined {
  const code = line.code ?? '';
  const type = code.startsWith(CODE_PREFIX) ? code.slice(CODE_PREFIX.length) : line.type;
  return REASONS[type]?.() ?? REASONS[line.type.replaceAll('.', '_')]?.() ?? REASONS[line.type]?.();
}

/** The types this build has a reason for. */
export const LEFT_OUT_TYPES: readonly string[] = Object.keys(REASONS);
