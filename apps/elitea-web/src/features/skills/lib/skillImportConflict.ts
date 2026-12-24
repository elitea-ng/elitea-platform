/**
 * What the skill import dialog says when a name in the file is already taken
 * (#4508): which existing skill the choice applies to, whether Replace can run
 * and why not in words, the duplicate's name, and the line that says what the
 * choice does. Pure, so every state of the dialog is a function of the check's
 * answer and the person's pick.
 */
import type { SkillNameMatch } from '@/shared/api/generated/model';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';
import { createdOnText } from '@/shared/ui/ImportConflict';

import type { SkillNameCheck } from '../api/skillsApi';
import type { SkillImportOutcome, SkillImportResponse, SkillImportResultEntry } from '../model/types';
import type { SkillImportPreview } from './skillImport';

/** The refusals of an import that asked (`on_conflict=ask`), by their wire code. */
type SkillConflictCode = 'skill_name_exists' | 'skill_target_changed' | 'skill_base_not_draft' | 'skill_replace_ambiguous';

const CONFLICT_CODES: readonly string[] = ['skill_name_exists', 'skill_target_changed', 'skill_base_not_draft', 'skill_replace_ambiguous'];

/** A conflict the dialog shows: the matches, the duplicate names, and the server's code when the import itself refused. */
export interface SkillConflictState extends SkillNameCheck {
  readonly code: SkillConflictCode;
}

/** The 409 `SkillImportConflict` of an import, else undefined. */
export function skillConflictOf(cause: unknown): SkillConflictState | undefined {
  if (!(cause instanceof EliteaApiError) || cause.failure.kind !== 'http' || cause.failure.status !== 409) return undefined;
  const body = cause.failure.body as { code?: unknown; matches?: unknown; suggested_names?: unknown } | null | undefined;
  const code = body?.code;
  if (typeof code !== 'string' || !CONFLICT_CODES.includes(code)) return undefined;
  const suggested = Array.isArray(body?.suggested_names) ? (body.suggested_names as readonly { name: string; suggested_name: string }[]) : [];
  return {
    code: code as SkillConflictCode,
    matches: Array.isArray(body?.matches) ? (body.matches as readonly SkillNameMatch[]) : [],
    suggestedNames: Object.fromEntries(suggested.map((entry) => [entry.name, entry.suggested_name])),
  };
}

export interface SkillConflictView {
  readonly title: string;
  readonly lines: readonly string[];
  /** Several skills hold the one name: the person picks which Replace overwrites. */
  readonly pickable: readonly SkillNameMatch[];
  /** The skill Replace overwrites; undefined when none is chosen or Replace cannot be offered. */
  readonly target: SkillNameMatch | undefined;
  /** Why Replace cannot run, in words; undefined when it can. */
  readonly replaceReason: string | undefined;
  readonly duplicateLabel: string;
  /** False when the server named no skill (the member may not list skills): only Cancel and the duplicate are offered. */
  readonly canOfferReplace: boolean;
  /**
   * The `base_state` of every other skill a plugin Replace overwrites, by id.
   * Sent as `expected_bases`, so each of them is protected against an edit made
   * after the check, as the `target` is by `expected_base`.
   */
  readonly otherStates: Readonly<Record<string, string>>;
}

/** The answer named no skill: a member who may create skills but not list them is told only that the name is taken. */
function namesNoSkill(conflict: SkillConflictState): boolean {
  return conflict.code === 'skill_name_exists' && conflict.matches.length === 0;
}

function hiddenView(preview: SkillImportPreview): SkillConflictView {
  return {
    title:
      preview.kind === 'plugin'
        ? t('skills.import.conflict.titleSome', 'Some skills in this file already exist')
        : t('skills.import.conflict.title', 'A skill named "{{name}}" already exists', { name: preview.name }),
    lines: [
      t('skills.import.conflict.hidden', 'You may not see the skills of this project, so you cannot replace the existing one. You can create a duplicate under a new name instead.'),
    ],
    pickable: [],
    target: undefined,
    replaceReason: undefined,
    duplicateLabel: t('skills.import.conflict.duplicateGeneric', 'Create duplicate'),
    canOfferReplace: false,
    otherStates: {},
  };
}

function groupByName(matches: readonly SkillNameMatch[]): ReadonlyMap<string, readonly SkillNameMatch[]> {
  const groups = new Map<string, SkillNameMatch[]>();
  for (const match of matches) groups.set(match.name, [...(groups.get(match.name) ?? []), match]);
  return groups;
}

function blockedText(match: SkillNameMatch): string | undefined {
  if (match.can_replace) return undefined;
  return match.blocked_reason === 'no_update_permission'
    ? t('skills.import.conflict.noPermission', 'You may not change this skill, so it cannot be replaced.')
    : t('skills.import.conflict.notDraft', 'Its base version is not a draft, so it cannot be replaced.');
}

/** The Replace reason for the conflict as it stands, or undefined when Replace can run. */
function replaceReasonOf(
  preview: SkillImportPreview,
  groups: ReadonlyMap<string, readonly SkillNameMatch[]>,
  conflict: SkillConflictState,
  target: SkillNameMatch | undefined,
): string | undefined {
  const several = [...groups.values()].some((group) => group.length > 1);
  if (conflict.code === 'skill_replace_ambiguous' || (preview.kind === 'plugin' && several)) {
    return t('skills.import.conflict.ambiguous', 'Several skills share a name, so none can be replaced. Create a duplicate instead.');
  }
  if (preview.kind === 'plugin') {
    if (target === undefined) return t('skills.import.conflict.pick', 'Choose the skill to replace.');
    const blocked = [...groups.values()].flat().find((match) => !match.can_replace);
    return blocked === undefined ? undefined : blockedText(blocked);
  }
  if (target === undefined) return t('skills.import.conflict.pick', 'Choose the skill to replace.');
  return blockedText(target);
}

function duplicateLabelOf(groups: ReadonlyMap<string, readonly SkillNameMatch[]>, conflict: SkillConflictState): string {
  const only = groups.size === 1 ? [...groups.keys()][0] : undefined;
  const suggested = only === undefined ? undefined : conflict.suggestedNames[only];
  return suggested === undefined
    ? t('skills.import.conflict.duplicateGeneric', 'Create duplicate')
    : t('skills.import.conflict.duplicate', 'Create duplicate as "{{newName}}"', { newName: suggested });
}

function titleOf(groups: ReadonlyMap<string, readonly SkillNameMatch[]>): string {
  const first = [...groups.keys()][0] ?? '';
  return groups.size === 1
    ? t('skills.import.conflict.title', 'A skill named "{{name}}" already exists', { name: first })
    : t('skills.import.conflict.titleMany', '{{count}} skills in this file already exist', { count: groups.size });
}

function linesOf(preview: SkillImportPreview, groups: ReadonlyMap<string, readonly SkillNameMatch[]>, conflict: SkillConflictState, target: SkillNameMatch | undefined): string[] {
  const lines: string[] = [];
  if (conflict.code === 'skill_target_changed') {
    lines.push(t('skills.import.conflict.changed', 'This skill changed since you looked. Check it and choose again.'));
  }
  if (groups.size > 1) lines.push([...groups.keys()].join(', '));
  const only = groups.size === 1 ? [...groups.values()][0] : undefined;
  if (only?.length === 1 && only[0] !== undefined) lines.push(createdOnText(only[0].created_at));
  lines.push(t('skills.import.conflict.switch', 'Agents and chats that use its base version will switch to the new text.'));
  lines.push(t('skills.import.conflict.saved', 'The current version is saved, and you can restore it from Versions.'));
  if (target !== undefined && preview.kind !== 'plugin' && preview.fileCount < target.package_file_count) {
    lines.push(t('skills.import.conflict.removes', 'Replace removes the {{count}} files of the existing skill.', { count: target.package_file_count }));
  }
  return lines;
}

function otherStatesOf(
  preview: SkillImportPreview,
  groups: ReadonlyMap<string, readonly SkillNameMatch[]>,
  target: SkillNameMatch | undefined,
  replaceReason: string | undefined,
): Readonly<Record<string, string>> {
  if (preview.kind !== 'plugin' || replaceReason !== undefined) return {};
  return Object.fromEntries([...groups.values()].flat().filter((match) => match.id !== target?.id).map((match) => [match.id, match.base_state]));
}

/** The dialog's conflict state, from the check's (or the refusal's) matches and the pick the person made. */
export function skillConflictView(preview: SkillImportPreview, conflict: SkillConflictState, pickedId: string | undefined): SkillConflictView {
  if (namesNoSkill(conflict)) return hiddenView(preview);
  const groups = groupByName(conflict.matches);
  const only = groups.size === 1 ? [...groups.values()][0] : undefined;
  const pickable = preview.kind !== 'plugin' && only !== undefined && only.length > 1 ? only : [];
  const picked = pickable.length > 0 ? pickable.find((match) => match.id === pickedId) : only?.[0];
  // A plugin takes one Replace for all its skills. The server wants one
  // target_id with its expected_base, so the first match stands for the choice;
  // every other colliding skill has exactly one match (otherwise Replace is not
  // offered) and is replaced by the same request, with its own state in
  // expected_bases.
  const pluginTarget = preview.kind === 'plugin' ? [...groups.values()].flat()[0] : undefined;
  const target = preview.kind === 'plugin' ? pluginTarget : picked;
  const replaceReason = replaceReasonOf(preview, groups, conflict, target);
  const otherStates = otherStatesOf(preview, groups, target, replaceReason);
  return {
    title: titleOf(groups),
    lines: linesOf(preview, groups, conflict, target),
    pickable,
    target: replaceReason === undefined ? target : undefined,
    replaceReason,
    duplicateLabel: duplicateLabelOf(groups, conflict),
    canOfferReplace: true,
    otherStates,
  };
}

function resultsOf(answer: SkillImportResponse): readonly SkillImportResultEntry[] {
  return 'results' in answer && answer.results !== undefined ? answer.results : [];
}

function manyMessage(results: readonly SkillImportResultEntry[]): string {
  const replaced = results.filter((entry) => entry.outcome === 'replaced').length;
  const base = t('skills.import.done.many', 'Imported {{count}} skills.', { count: results.length });
  if (replaced === 0) return base;
  return `${base} ${t('skills.import.done.manyReplaced', '{{count}} replaced; each old version is saved in Versions.', { count: replaced })}`;
}

/** What the import wrote, as one skill: from its `results[]` entry, else from the answer itself. */
function oneOutcome(answer: SkillImportResponse): { name: string; outcome: SkillImportOutcome | undefined; saved: string | undefined } {
  const single = resultsOf(answer)[0];
  return {
    name: single?.name ?? ('name' in answer ? answer.name : ''),
    outcome: single?.outcome ?? answer.outcome,
    saved: single?.saved_version_name ?? answer.saved_version_name,
  };
}

/** The sentence the toast says: the real final name, or the real saved version name. */
export function importDoneMessage(answer: SkillImportResponse): string {
  const results = resultsOf(answer);
  if (results.length > 1) return manyMessage(results);
  const { name, outcome, saved } = oneOutcome(answer);
  if (outcome === 'replaced' && saved !== undefined) {
    return t('skills.import.done.replaced', 'Replaced "{{name}}". The old version is saved as {{version}}; restore it from Versions.', { name, version: saved });
  }
  if (outcome === 'duplicated') return t('skills.import.done.duplicated', 'Created the duplicate "{{name}}".', { name });
  return answer.notice ?? t('skills.import.done.created', 'Imported "{{name}}".', { name });
}

/** The skill to open after an import: the one skill it wrote, else none. */
export function importedSkillId(answer: SkillImportResponse): string | undefined {
  const results = resultsOf(answer);
  if (results.length === 1) return results[0]?.skill_id;
  if (results.length > 1) return undefined;
  return 'id' in answer ? String(answer.id) : undefined;
}
