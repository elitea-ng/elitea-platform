/**
 * The skills a run applied to a reply, as steps of the reply (#4091).
 *
 * A skill reaches a reply three ways: pinned to the conversation, written as
 * `~name` in the message, or loaded by the model itself. The run reports each
 * skill it applied once, as `invoked_skills` (client contract 1.121): in the
 * `response_metadata` of the final frame of a live turn, and in the message's
 * `meta` after a reload. A skill the model loaded already has its own
 * `load_skill` step, so only the others are added here: without them nothing in
 * the steps said that a pinned or mentioned skill was applied at all.
 *
 * The step is a synthetic tool action named `skill_applied`, which
 * `resolveSemanticStepPresentation` reads as "Skill applied: <name>".
 */
import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

import type { ChatMessage } from './convertMessagesToChatHistory.types';

export const SKILL_APPLIED_STEP = 'skill_applied';

/** How the step reads: "Skill applied: <name>", in the Skill category. */
export function appliedSkillPresentation(target: string): { readonly category: 'skill'; readonly labelKey: string; readonly labelDefault: string; readonly target: string } {
  return { category: 'skill', labelKey: 'features.chatMessages.stepCategory.skillApplied', labelDefault: 'Skill applied:', target: target || 'Skill' };
}

/** The most skills shown; a message uses at most five, and a run reports each once. */
const MAX_APPLIED_SKILLS = 24;

function nameOf(entry: unknown): string | undefined {
  if (entry === null || typeof entry !== 'object') return undefined;
  const record = entry as Record<string, unknown>;
  if (record['loaded_by_model'] === true) return undefined;
  const name = typeof record['name'] === 'string' ? record['name'].trim() : '';
  return name === '' ? undefined : name;
}

/** The names of the skills applied to this reply, each once, in the order the run reported them. */
export function appliedSkillNames(message: Pick<ChatMessage, 'responseMetadata'> & { readonly invokedSkills?: unknown }): readonly string[] {
  const raw = message.responseMetadata?.['invoked_skills'] ?? message.invokedSkills;
  if (!Array.isArray(raw)) return [];
  const names = new Set<string>();
  for (const entry of raw.slice(0, MAX_APPLIED_SKILLS) as readonly unknown[]) {
    const name = nameOf(entry);
    if (name !== undefined) names.add(name);
  }
  return [...names];
}

/** One finished step per applied skill, to show before the reply's other steps. */
export function appliedSkillActions(names: readonly string[], firstAction: Pick<ToolActionDraft, 'created_at' | 'timestamp' | 'ended_at'> | undefined): readonly ToolActionDraft[] {
  return names.map((name) => ({
    type: 'tool',
    name: SKILL_APPLIED_STEP,
    id: `${SKILL_APPLIED_STEP}:${name}`,
    status: 'complete',
    toolInputs: { name },
    created_at: firstAction?.created_at ?? '',
    ended_at: firstAction?.created_at ?? '',
    timestamp: firstAction?.timestamp ?? '',
  }));
}
