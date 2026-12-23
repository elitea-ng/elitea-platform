import { SKILL_TRIGGER } from '../constants/mention.constants';
import { parseMentionRanges } from '../utils/instructionsMention.utils';

/** A skill the composer can mention, as far as its argument hint needs. */
interface HintedSkill {
  readonly name: string;
  readonly argumentHint?: string | undefined;
}

/**
 * The `argument-hint` of the skill that `text` ends with (#4501): `text` ends with a committed `~Name` token, then
 * only blanks, so no argument is typed yet. Shown dimmed after the text, never part of it. `undefined` for a skill
 * without a hint, for text that goes on after the token, and for a token that is not a known skill.
 */
export function skillArgumentHint(text: string, items: readonly (HintedSkill & { readonly isToolkit?: boolean })[]): string | undefined {
  const last = parseMentionRanges(text, items, SKILL_TRIGGER).at(-1);
  if (last === undefined || !/^[ \t]*$/.test(text.slice(last.end))) return undefined;
  const name = text.slice(last.start + 1, last.end);
  const hint = items.find((item) => item.name === name)?.argumentHint;
  return hint === undefined || hint === '' ? undefined : hint;
}
