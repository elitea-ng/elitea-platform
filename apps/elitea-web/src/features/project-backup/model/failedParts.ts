/**
 * The parts of a restore that failed after the objects were written (state
 * `partial`, issue 3920). The report of the restore names each with a reason;
 * the contract does not type that list yet, so it is read defensively here.
 */
import { t } from '@/shared/i18n';

export interface FailedPart {
  readonly part: string;
  readonly reason: string;
}

/** The failed parts of a restore, as the report lists them; anything that is not a part is ignored. */
export function failedPartsOf(job: object): FailedPart[] {
  const raw = (job as { failed_parts?: unknown }).failed_parts;
  if (!Array.isArray(raw)) return [];
  return raw.flatMap((entry: unknown) => {
    if (typeof entry !== 'object' || entry === null) return [];
    const { part, reason } = entry as { part?: unknown; reason?: unknown };
    return typeof part === 'string' ? [{ part, reason: typeof reason === 'string' ? reason : '' }] : [];
  });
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

export function partReasonText(reason: string): string {
  switch (reason) {
    case 'secrets_not_allowed':
      return t('projectBackup.partReason.secretsNotAllowed', 'The platform setting that allows passwords and keys was turned off before they were read.');
    case 'members_not_allowed':
      return t('projectBackup.partReason.membersNotAllowed', 'You lack the rights to see, add and change the users of this project.');
    case 'archive_unreadable':
      return t('projectBackup.partReason.archiveUnreadable', 'The file could not be read for this part.');
    default:
      return t('projectBackup.partReason.other', 'The part could not be written.');
  }
}
