/**
 * The categories of a backup (issue 3920) and the words for them.
 *
 * Every `t()` call is a literal on purpose: `scripts/i18n-backfill.mjs` reads
 * literal call sites only, so a table of keys would render and never reach
 * the catalogues.
 */
import type { BackupCategoryId, BackupCategoryUnavailableReason } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

/** The order the dialogs list the categories in: what is always there first, what is most sensitive last. */
export const CATEGORY_ORDER: readonly BackupCategoryId[] = [
  'definitions',
  'agent_memory',
  'chats',
  'members',
  'run_history',
  'secrets',
];

export function categoryLabel(category: BackupCategoryId): string {
  switch (category) {
    case 'definitions':
      return t('projectBackup.category.definitions', 'Definitions and skill files');
    case 'agent_memory':
      return t('projectBackup.category.agentMemory', 'Agent memory');
    case 'chats':
      return t('projectBackup.category.chats', 'Chats');
    case 'members':
      return t('projectBackup.category.members', 'Members and roles');
    case 'run_history':
      return t('projectBackup.category.runHistory', 'Run history');
    case 'secrets':
      return t('projectBackup.category.secrets', 'Passwords and keys');
  }
}

export function categoryHelp(category: BackupCategoryId): string {
  switch (category) {
    case 'definitions':
      return t(
        'projectBackup.categoryHelp.definitions',
        'Agents, pipelines, toolkits without credentials, skills with their files, variables, tags and folders. Always included.',
      );
    case 'agent_memory':
      return t(
        'projectBackup.categoryHelp.agentMemory',
        'What the agents of the project remember for everyone. It is checked for passwords and keys like any other text.',
      );
    case 'chats':
      return t(
        'projectBackup.categoryHelp.chatsShort',
        'Chats with their attachments, and your personal memory. A restored chat is closed history: its messages cannot run again.',
      );
    case 'members':
      return t(
        'projectBackup.categoryHelp.members',
        'Who belongs to the project and which roles they hold. A restore matches people and never creates or invites anyone.',
      );
    case 'run_history':
      return t(
        'projectBackup.categoryHelp.runHistory',
        'Pipeline runs, evaluation runs and their evidence. It is read-only history: it is never resumed and never counts for budgets.',
      );
    case 'secrets':
      return t(
        'projectBackup.categoryHelp.secrets',
        'Named secrets and the secret values of the credentials and toolkits of this project. Needs a passphrase.',
      );
  }
}

/** Why a category cannot be chosen, in a sentence. */
export function unavailableText(reason: BackupCategoryUnavailableReason | null | undefined): string {
  if (reason === null || reason === undefined) return t('projectBackup.unavailable.other', 'This cannot be chosen now.');
  switch (reason) {
    case 'setting_off':
      return t('projectBackup.unavailable.settingOff', 'An administrator of the platform has not allowed backups to hold this.');
    case 'permission_missing':
      return t('projectBackup.unavailable.permissionMissing', 'You need more rights in this project to include this.');
    case 'passphrase_required':
      return t('projectBackup.unavailable.passphraseRequired', 'Set a passphrase to include this.');
    case 'not_in_archive':
      return t('projectBackup.unavailable.notInArchive', 'This file does not hold it.');
    case 'not_yet_available':
      return t('projectBackup.unavailable.notYetAvailable', 'Not available yet on this server.');
    case 'target_rule':
      return t('projectBackup.unavailable.targetRule', 'A rule of the project you restore into would remove it.');
    case 'directory_managed':
      return t('projectBackup.unavailable.directoryManaged', 'Your directory manages this.');
    case 'setting_unreadable':
      return t('projectBackup.unavailable.settingUnreadable', 'The platform setting that allows this could not be read, so it counts as off.');
  }
}

/** What a restore does with chats: closed history, and writers who are not matched are shown by name. */
export function chatsRestoreText(): string {
  return t(
    'projectBackup.chats.restoreNote',
    'A restored chat is closed history: its messages cannot run again. A writer who has no account here shows as a name marked as restored.',
  );
}

/** A caveat on something that is in the file: the count and what it means. */
export function noteText(type: string, count: number): string {
  switch (type) {
    case 'chat_attachments_not_scanned':
      return t(
        'projectBackup.notes.attachmentsNotScanned',
        '{{count}} chat attachments that are not text (images, PDF files) are in the file. They are not checked for passwords and keys.',
        { count },
      );
    default:
      return t('projectBackup.notes.other', '{{count}} objects are in the file with a caveat.', { count });
  }
}

/** What a backup or a restore could not take of a category, as a sentence with the count. */
export function leftOutText(reason: string | null | undefined, count: number): string {
  if (reason === null || reason === undefined) return t('projectBackup.leftOut.other', '{{count}} objects were left out.', { count });
  switch (reason) {
    case 'private_chats_of_others':
      return t('projectBackup.leftOut.privateChats', '{{count}} private chats of other members were left out.', { count });
    case 'not_in_archive':
      return t('projectBackup.leftOut.notInArchive', '{{count}} objects are not in the file.', { count });
    case 'not_yet_available':
      return t('projectBackup.leftOut.notYetAvailable', '{{count}} objects were left out: this server cannot hold them yet.', { count });
    case 'setting_off':
      return t('projectBackup.leftOut.settingOff', '{{count}} objects were left out: a setting of the platform does not allow them.', { count });
    case 'hidden_value':
      return t('projectBackup.leftOut.hiddenValue', '{{count}} values hidden from people were left out. Enter them again after a restore.', { count });
    default:
      return t('projectBackup.leftOut.other', '{{count}} objects were left out.', { count });
  }
}

/** Why attachments of chats cannot be restored. */
function attachmentRestoreText(reason: string, count: number): string | undefined {
  switch (reason) {
    case 'attachment_not_valid':
      return t('projectBackup.cannotRestore.attachmentNotValid', '{{count}} attachments cannot be restored: the file is not valid.', { count });
    case 'attachment_too_large':
      return t('projectBackup.cannotRestore.attachmentTooLarge', '{{count}} attachments cannot be restored: the file is larger than this platform accepts.', { count });
    default:
      return undefined;
  }
}

/** The reasons a restore skips an object that is not valid here, and the general one. */
function notValidText(reason: string, count: number): string {
  switch (reason) {
    case 'credential_not_valid':
      return t('projectBackup.cannotRestore.credentialNotValid', '{{count}} cannot be restored: the saved credential is not valid here.', { count });
    case 'credential_not_allowed':
      return t('projectBackup.cannotRestore.credentialNotAllowed', '{{count}} cannot be restored: you may not write this credential, or its type is not allowed here.', { count });
    case 'suite_not_valid':
      return t('projectBackup.cannotRestore.suiteNotValid', '{{count}} cannot be restored: the evaluation suite is not valid here.', { count });
    case 'dimension_not_valid':
      return t('projectBackup.cannotRestore.dimensionNotValid', '{{count}} cannot be restored: the evaluation dimension is not valid here.', { count });
    default:
      return t('projectBackup.cannotRestore.other', '{{count}} cannot be restored.', { count });
  }
}

/** Why some objects of a category cannot be restored. */
export function cannotRestoreText(reason: string, count: number): string {
  const attachment = attachmentRestoreText(reason, count);
  if (attachment !== undefined) return attachment;
  switch (reason) {
    case 'person_not_found':
      return t('projectBackup.cannotRestore.personNotFound', '{{count}} cannot be restored: the people are not members of the project you restore into.', { count });
    case 'person_erased':
      return t('projectBackup.cannotRestore.personErased', '{{count}} cannot be restored: the accounts of the people no longer exist.', { count });
    case 'retention_would_remove':
      return t('projectBackup.cannotRestore.retention', '{{count}} cannot be restored: the retention rules of the project you restore into would remove them.', { count });
    case 'secret_exists':
      return t('projectBackup.cannotRestore.secretExists', '{{count}} are kept as they are: a secret of that name already exists in the project you restore into.', { count });
    case 'directory_managed':
      return t('projectBackup.cannotRestore.directoryManaged', '{{count}} cannot be restored: your directory manages them.', { count });
    case 'role_above_own':
      return t('projectBackup.cannotRestore.roleAboveOwn', '{{count}} cannot be restored: the role is above your own rights.', { count });
    case 'person_not_confirmed':
      return t('projectBackup.cannotRestore.personNotConfirmed', '{{count}} cannot be restored: nobody confirmed the e-mail address of the account.', { count });
    case 'role_not_found':
      return t('projectBackup.cannotRestore.roleNotFound', '{{count}} cannot be restored: the role does not exist in the project you restore into.', { count });
    case 'already_member':
      return t('projectBackup.cannotRestore.alreadyMember', '{{count}} are members already and keep the roles they have.', { count });
    case 'secret_not_valid':
      return t('projectBackup.cannotRestore.secretNotValid', '{{count}} cannot be restored: the secret is not valid here.', { count });
    default:
      return notValidText(reason, count);
  }
}

/** The types a backup holds as definitions. */
function definitionTypeLabel(type: string): string | undefined {
  switch (type) {
    case 'agent':
      return t('projectBackup.objectType.agent', 'Agents');
    case 'pipeline':
      return t('projectBackup.objectType.pipeline', 'Pipelines');
    case 'application':
      return t('projectBackup.objectType.application', 'Agents and pipelines');
    case 'skill':
      return t('projectBackup.objectType.skill', 'Skills');
    case 'toolkit':
      return t('projectBackup.objectType.toolkit', 'Toolkits');
    case 'folder':
      return t('projectBackup.objectType.folder', 'Folders');
    case 'dataset':
      return t('projectBackup.objectType.dataset', 'Evaluation datasets');
    case 'suite':
      return t('projectBackup.objectType.suite', 'Evaluation suites');
    case 'dimension':
      return t('projectBackup.objectType.dimension', 'Evaluation dimensions');
    default:
      return undefined;
  }
}

/** The types that run or carry content: schedules and the like, memory, and what the private categories hold. */
function contentTypeLabel(type: string): string | undefined {
  switch (type) {
    case 'schedule':
      return t('projectBackup.objectType.schedule', 'Schedules');
    case 'trigger':
    case 'pipeline_triggers':
      return t('projectBackup.objectType.trigger', 'Triggers');
    case 'webhook':
      return t('projectBackup.objectType.webhook', 'Webhooks');
    case 'heartbeat':
      return t('projectBackup.objectType.heartbeat', 'Heartbeats');
    case 'secret':
      return t('projectBackup.objectType.secret', 'Secrets');
    case 'credential':
      return t('projectBackup.objectType.credential', 'Saved credentials');
    case 'memory':
      return t('projectBackup.objectType.memory', 'Memory entries');
    case 'member':
      return t('projectBackup.objectType.member', 'Members');
    case 'run':
      return t('projectBackup.objectType.run', 'Runs');
    default:
      return undefined;
  }
}

/** The types of the chats category: chats, their attachments, personal memory, and the chats that are never held. */
function chatTypeLabel(type: string): string | undefined {
  switch (type) {
    case 'chat':
      return t('projectBackup.objectType.chat', 'Chats');
    case 'attachment':
      return t('projectBackup.objectType.attachment', 'Chat attachments');
    case 'personal_memory':
      return t('projectBackup.objectType.personalMemory', 'Personal memory entries');
    case 'chats_other_sources':
      return t('projectBackup.objectType.chatsOtherSources', 'Chats of support, evaluation, heartbeat and local work');
    default:
      return undefined;
  }
}

/** The name of an object type (`agent`, `pipeline`, ...); a type this build does not know is printed as the server wrote it. */
export function objectTypeLabel(type: string): string {
  return definitionTypeLabel(type) ?? contentTypeLabel(type) ?? chatTypeLabel(type) ?? type.replaceAll('_', ' ');
}

/** What a restore does with one person of the file: added, or why not. */
export function personActionText(action: string): string {
  switch (action) {
    case 'add':
      return t('projectBackup.people.action.add', 'Will be added');
    case 'person_not_found':
      return t('projectBackup.people.action.notFound', 'Left out: no account with this address here');
    case 'person_not_confirmed':
      return t('projectBackup.people.action.notConfirmed', 'Left out: nobody confirmed the address of the account');
    case 'person_erased':
      return t('projectBackup.people.action.erased', 'Left out: the account no longer exists');
    case 'directory_managed':
      return t('projectBackup.people.action.directoryManaged', 'Left out: your directory manages this person');
    case 'role_above_own':
      return t('projectBackup.people.action.roleAboveOwn', 'Left out: a role is above your own rights');
    case 'role_not_found':
      return t('projectBackup.people.action.roleNotFound', 'Left out: a role does not exist in the project you restore into');
    case 'already_member':
      return t('projectBackup.people.action.alreadyMember', 'Already a member: keeps the roles they have');
    default:
      return action.replaceAll('_', ' ');
  }
}
