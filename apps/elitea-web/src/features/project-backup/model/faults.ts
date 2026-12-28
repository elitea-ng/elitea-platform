/**
 * The fault of a backup or restore call, as a sentence for a person (issue 3920).
 *
 * The server answers every refusal with a `code` (`backup.in_progress`, ...),
 * its own English sentence in `error` and a `support_ref`. The code has a
 * translated sentence here; a code this build does not know falls back to the
 * server's sentence, then to the caller's own words.
 */
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { serverErrorSentence } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';

/** The `code` of a refused call, or undefined for anything else (network, abort, an unknown body). */
export function faultCodeOf(error: unknown): string | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return undefined;
  const body = error.failure.body;
  if (typeof body !== 'object' || body === null) return undefined;
  const code = (body as Record<string, unknown>)['code'];
  return typeof code === 'string' ? code : undefined;
}

function passphraseFaultText(code: string): string | undefined {
  switch (code) {
    case 'backup.passphrase_required':
      return t('projectBackup.fault.passphraseRequired', 'This needs a passphrase. Enter the passphrase of the file.');
    case 'backup.passphrase_too_weak':
      return t('projectBackup.fault.passphraseTooWeak', 'The passphrase is too short or too weak. Choose a longer one.');
    case 'backup.passphrase_wrong':
      return t('projectBackup.fault.passphraseWrong', 'The passphrase is wrong. Nothing was read.');
    case 'backup.too_many_attempts':
      return t('projectBackup.fault.tooManyAttempts', 'Too many attempts to open a file. Wait a while and try again.');
    default:
      return undefined;
  }
}

function archiveFaultText(code: string): string | undefined {
  switch (code) {
    case 'backup.archive_unreadable':
      return t('projectBackup.fault.archiveUnreadable', 'This file is not a backup, or it is damaged or has been changed. Nothing was read.');
    case 'backup.archive_unsupported_version':
      return t('projectBackup.fault.archiveUnsupportedVersion', 'This file was made by a newer version of the platform and cannot be read here.');
    case 'backup.archive_limits_exceeded':
      return t('projectBackup.fault.archiveLimits', 'This file is larger or holds more than the platform accepts.');
    case 'backup.preview_not_found':
      return t('projectBackup.fault.previewNotFound', 'The preview has expired. Choose the file again.');
    default:
      return undefined;
  }
}

function jobFaultText(code: string): string | undefined {
  switch (code) {
    case 'backup.failed':
      return t('projectBackup.fault.failed', 'The backup failed. Nothing was kept.');
    case 'backup.restore_failed':
      return t('projectBackup.fault.restoreFailed', 'The restore failed. The definitions are all written or none is.');
    case 'backup.scan_failed':
      return t('projectBackup.fault.scanFailed', 'A text could not be checked for passwords and keys, so the backup was stopped.');
    case 'backup.storage_unavailable':
      return t('projectBackup.fault.storageUnavailable', 'The storage of the platform was not available. Try again later.');
    case 'backup.restore_incomplete':
      return t('projectBackup.fault.restoreIncomplete', 'The objects were restored, but some later parts failed.');
    case 'backup.no_longer_allowed':
      return t('projectBackup.fault.noLongerAllowed', 'You lost the right to do this, or your account was suspended, before the restore started.');
    case 'backup.restore_too_late':
      return t('projectBackup.fault.restoreTooLate', 'The restore has already written the definitions and cannot be canceled now.');
    default:
      return undefined;
  }
}

function stateFaultText(code: string): string | undefined {
  switch (code) {
    case 'backup.busy':
      return t('projectBackup.fault.busy', 'The server is busy. Try again in a moment.');
    case 'backup.in_progress':
      return t('projectBackup.fault.inProgress', 'A backup or a restore is already running in this project. Wait until it ends.');
    case 'backup.limit_reached':
      return t('projectBackup.fault.limitReached', 'The server keeps no more backups for this project. Delete one first.');
    case 'backup.category_unavailable':
      return t('projectBackup.fault.categoryUnavailable', 'One of the chosen categories is not available. Reload the page and choose again.');
    case 'backup.project_create_not_allowed':
      return t('projectBackup.fault.projectCreateNotAllowed', 'You may not create a project. Restore into this project instead.');
    case 'backup.audit_unavailable':
      return t('projectBackup.fault.auditUnavailable', 'The action could not be recorded in the audit log, so nothing was done. Try again later.');
    case 'backup.not_found':
      return t('projectBackup.fault.notFound', 'This backup no longer exists.');
    case 'backup.not_ready':
      return t('projectBackup.fault.notReady', 'The backup is not finished yet.');
    case 'backup.running':
      return t('projectBackup.fault.running', 'The backup is still running. Cancel it first.');
    default:
      return undefined;
  }
}

function rightsFaultText(code: string): string | undefined {
  switch (code) {
    case 'backup.members_not_allowed':
      return t('projectBackup.fault.membersNotAllowed', 'Members need the rights to see, add and change the users of this project. Ask a project administrator.');
    case 'backup.secrets_not_allowed':
      return t('projectBackup.fault.secretsNotAllowed', 'Passwords and keys are not allowed in a backup by the platform settings, or you lack the rights to the secrets of this project.');
    case 'backup.secrets_need_encryption':
      return t('projectBackup.fault.secretsNeedEncryption', 'This file holds passwords and keys but is not encrypted, so it is refused. Make a new backup with a passphrase.');
    case 'backup.private_content_not_allowed':
      return t('projectBackup.fault.privateContentNotAllowed', 'The platform settings do not allow the chats of other members in a backup.');
    case 'backup.project_suspended':
      return t('projectBackup.fault.projectSuspended', 'The project is suspended, so nothing can be restored into it.');
    default:
      return undefined;
  }
}

/** The sentence of a code the platform names (also the `error_reason` of a failed job), or undefined. */
export function codedFaultText(code: string): string | undefined {
  // The reason of a job is the bare word (`restore_incomplete`), the fault of a call has the prefix.
  const named = code.startsWith('backup.') ? code : `backup.${code}`;
  return passphraseFaultText(named) ?? archiveFaultText(named) ?? jobFaultText(named) ?? stateFaultText(named) ?? rightsFaultText(named);
}

/** The sentence for a failed call: the code's own text, else the server's sentence, else `fallback`. */
export function faultText(error: unknown, fallback: string): string {
  const code = faultCodeOf(error);
  const coded = code === undefined ? undefined : codedFaultText(code);
  if (coded !== undefined) return coded;
  if (error instanceof EliteaApiError && error.failure.kind === 'http') {
    return serverErrorSentence(error.failure.body) ?? fallback;
  }
  return fallback;
}
