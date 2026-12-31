/**
 * What the Fork dialog copies: an agent or a pipeline (with what it nests), or one
 * skill, or one toolkit. The last two are a fork of their own: no agent is in the
 * body, and the entity is the whole copy.
 */
export type ForkKind = 'agent' | 'pipeline' | 'skill' | 'toolkit';

/** A skill or a toolkit: the fork has no agent, and no list of what it carries. */
export function isStandaloneFork(kind: ForkKind): kind is 'skill' | 'toolkit' {
  return kind === 'skill' || kind === 'toolkit';
}
