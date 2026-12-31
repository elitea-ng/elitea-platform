import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';

/** The file the importer may be given: what the chat export writes. */
export const IMPORT_EXTENSIONS = ['json', 'zip'] as const;

/** The server's own bound (conversations/import.go ImportMaxBodyBytes); a larger file is refused here before it is sent. */
const IMPORT_MAX_BYTES = 64 * 1024 * 1024;

/** Why a file cannot be chosen, before anything is sent; `undefined` when it can. */
export function importFileProblem(file: File): string | undefined {
  const extension = file.name.split('.').pop()?.toLowerCase() ?? '';
  if (!(IMPORT_EXTENSIONS as readonly string[]).includes(extension)) {
    return t('features.chatConversationList.import.notChat', 'This is not a chat export. Choose a .json or .zip file that the chat export made.');
  }
  if (file.size > IMPORT_MAX_BYTES) {
    return t('features.chatConversationList.import.tooLarge', 'The file is too large to import.');
  }
  return undefined;
}

/** The server's code for a refused import (`error` in the body), or `undefined`. */
function refusalCode(error: unknown): string | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return undefined;
  const body = error.failure.body;
  const code = typeof body === 'object' && body !== null ? (body as Record<string, unknown>)['error'] : undefined;
  return typeof code === 'string' ? code : undefined;
}

/** What a failed import says, in words a person can act on. */
export function importFailureMessage(error: unknown): string {
  switch (refusalCode(error)) {
    case 'import_too_large':
    case 'import_too_many_messages':
    case 'import_message_too_large':
      return t('features.chatConversationList.import.tooLarge', 'The file is too large to import.');
    case 'import_not_a_file':
    case 'import_empty':
    case 'import_not_a_chat':
      return t('features.chatConversationList.import.notChat', 'This is not a chat export. Choose a .json or .zip file that the chat export made.');
    case 'import_incomplete':
    case 'import_bad_role':
    case 'import_bad_time':
    case 'import_bad_text':
      return t('features.chatConversationList.import.badContent', 'The file has content that cannot be imported. It may have been changed or cut short.');
    case undefined:
    default:
      return t('features.chatConversationList.import.failed', 'The chat could not be imported. Try again.');
  }
}
