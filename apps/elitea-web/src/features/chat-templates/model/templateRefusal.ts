import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';

/** The server's refusal code of a failed template write (`ChatTemplateRefusal.code`). */
function refusalCode(error: unknown): string | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return undefined;
  const body = error.failure.body as { readonly code?: unknown } | null;
  return typeof body?.code === 'string' ? body.code : undefined;
}

/** Why a template could not be saved, in the person's words. */
export function templateRefusalText(error: unknown): string {
  const code = refusalCode(error);
  if (code === 'chat_template_limit') return t('chatTemplates.error.limit', 'A project keeps at most 5 chat templates. Delete one to add another.');
  if (code === 'chat_template_name_taken') return t('chatTemplates.error.nameTaken', 'Another template of this project already has that name.');
  if (code === 'chat_template_participant_unavailable') return t('chatTemplates.error.unavailable', 'A participant is no longer in this project. Remove it and save again.');
  if (code === 'chat_template_conflict') return t('chatTemplates.error.conflict', 'Someone else changed the templates at the same moment. Try again.');
  return t('chatTemplates.error.failed', 'The template could not be saved. Try again.');
}
