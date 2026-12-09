import { t } from '@/shared/i18n';

import type { SkillValidationIssue } from '../model/publishTypes';
import { SKILL_DESCRIPTION_PUBLISH_MIN_LENGTH, SKILL_INSTRUCTIONS_PUBLISH_MIN_LENGTH } from './skillValidation';

const TOO_SHORT = /too short/i;
const CURRENTLY = /currently (\d+)/i;

function fieldMinimum(field: string | undefined): { readonly label: string; readonly min: number } | undefined {
  if (field === 'description') return { label: t('skills.form.description', 'Description'), min: SKILL_DESCRIPTION_PUBLISH_MIN_LENGTH };
  if (field === 'instructions') return { label: t('skills.form.instructions', 'Instructions'), min: SKILL_INSTRUCTIONS_PUBLISH_MIN_LENGTH };
  return undefined;
}

/**
 * One line of the publish dialog's report (issue 3398).
 *
 * The publish check's issues are English text from the server. A too-short
 * Description or Instructions is the block a user meets most, so it is said
 * in the user's language and names the field, its minimum and the current
 * count, the same numbers the editor's hint shows. Any other issue keeps the
 * server's own wording.
 */
export function publishIssueText(issue: SkillValidationIssue): string {
  const serverText = `${issue.issue ?? ''}${issue.fix ? ` — ${issue.fix}` : ''}`;
  const field = fieldMinimum(issue.field);
  const current = CURRENTLY.exec(issue.fix ?? '')?.[1];
  if (field === undefined || !TOO_SHORT.test(issue.issue ?? '') || current === undefined) return serverText;
  return t(
    'skills.publish.tooShort',
    '{{field}} needs at least {{min}} characters to publish (currently {{current}}). Make it longer in the editor, save, and publish again.',
    { field: field.label, min: field.min, current },
  );
}
