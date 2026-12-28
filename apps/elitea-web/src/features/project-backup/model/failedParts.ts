/**
 * The parts of a restore that failed after the objects were written (state
 * `partial`, issue 3920). The report of the restore names each with a reason.
 */
import type { ProjectRestoreOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

export type FailedPart = NonNullable<ProjectRestoreOutput['failed_parts']>[number];

/** The failed parts of a restore, as the report lists them. */
export function failedPartsOf(job: ProjectRestoreOutput): readonly FailedPart[] {
  return job.failed_parts ?? [];
}

export function partLabel(part: string): string {
  switch (part) {
    case 'secrets':
      return t('projectBackup.part.secrets', 'Passwords and keys');
    case 'members':
      return t('projectBackup.part.members', 'Members and roles');
    default:
      return part.replaceAll('_', ' ');
  }
}

export function partReasonText(reason: FailedPart['reason']): string {
  switch (reason) {
    case 'backup.secrets_not_allowed':
      return t('projectBackup.partReason.secretsNotAllowed', 'The platform setting that allows passwords and keys was turned off before they were read.');
    case 'backup.members_not_allowed':
      return t('projectBackup.partReason.membersNotAllowed', 'You lack the rights to see, add and change the users of this project.');
    case 'backup.archive_unreadable':
      return t('projectBackup.partReason.archiveUnreadable', 'The file could not be read for this part.');
    case 'backup.no_longer_allowed':
      return t('projectBackup.partReason.noLongerAllowed', 'You lost the right to write this part while the restore was running.');
    case 'backup.restore_failed':
      return t('projectBackup.partReason.other', 'The part could not be written.');
  }
}
