import { exceedsLimit } from '@/shared/lib/textLimits';

import type { SkillDraft, SkillWriteInput } from '../model/types';
import { t } from '@/shared/i18n';

import { isSkillNameRefused } from './skillExportName';
import { brokenHeaderMessage } from './skillImport';

export const SKILL_NAME_MAX_LENGTH = 128;
export const SKILL_DESCRIPTION_MAX_LENGTH = 512;
export const SKILL_INSTRUCTIONS_MAX_LENGTH = 50_000;

/**
 * The publish check's minimums (issue 3398). They are the server's numbers in
 * `services/elitea-main/internal/api/v2/skillpublish/validate.go`
 * (`minDescriptionLength`, `minInstructionsLength`), the same rule as the
 * legacy publish check. SAVE does not use them: a short draft is a valid
 * draft, and only publishing to the Marketplace needs the longer text.
 */
export const SKILL_DESCRIPTION_PUBLISH_MIN_LENGTH = 50;
export const SKILL_INSTRUCTIONS_PUBLISH_MIN_LENGTH = 100;

/**
 * The length the publish check measures: the trimmed text in characters
 * (code points), which is what the server counts
 * (`utf8.RuneCountInString(strings.TrimSpace(s))`). Counting the same way
 * keeps the editor's hint and the publish dialog's "currently N" in step, so
 * the hint never clears while the publish would still be refused.
 */
function publishLength(text: string): number {
  // A string's iterator yields code points, the unit Go's rune count uses.
  let count = 0;
  for (const _codePoint of text.trim()) count += 1;
  return count;
}

interface PublishShortfall {
  readonly min: number;
  readonly current: number;
}

/** The field's shortfall against its publish minimum, or `undefined` once it meets it. */
export function publishShortfall(text: string, min: number): PublishShortfall | undefined {
  const current = publishLength(text);
  return current < min ? { min, current } : undefined;
}

export interface SkillValidationErrors {
  readonly name?: string;
  readonly description?: string;
  readonly instructions?: string;
}

/** `savedName` is the name the skill already holds: it is not refused for having no export name (#4373). */
export function validateSkill(input: SkillWriteInput | SkillDraft, savedName?: string): SkillValidationErrors {
  const errors: { name?: string; description?: string; instructions?: string } = {};
  const name = input.name.trim();
  const description = input.description.trim();
  const instructions = input.instructions.trim();

  if (name === '') errors.name = 'Name is required.';
  else if (exceedsLimit(name, SKILL_NAME_MAX_LENGTH)) errors.name = `Name must be ${SKILL_NAME_MAX_LENGTH} characters or fewer.`;
  else if (isSkillNameRefused(name, savedName)) {
    errors.name = t(
      'skills.form.nameNoExport',
      'An export name needs at least one letter A-Z or digit, and the words "claude" and "anthropic" do not count. Add one to the name.',
    );
  }

  if (description === '') errors.description = 'Description is required.';
  else if (exceedsLimit(description, SKILL_DESCRIPTION_MAX_LENGTH)) {
    errors.description = `Description must be ${SKILL_DESCRIPTION_MAX_LENGTH} characters or fewer.`;
  }

  const brokenHeader = brokenHeaderMessage(input.instructions);
  if (brokenHeader !== undefined) errors.instructions = brokenHeader;
  else if (instructions === '') errors.instructions = 'Instructions are required.';
  else if (instructions.length > SKILL_INSTRUCTIONS_MAX_LENGTH) {
    errors.instructions = `Instructions must be ${SKILL_INSTRUCTIONS_MAX_LENGTH} characters or fewer.`;
  }

  return errors;
}

export function isSkillValid(input: SkillWriteInput | SkillDraft, savedName?: string): boolean {
  return Object.keys(validateSkill(input, savedName)).length === 0;
}
