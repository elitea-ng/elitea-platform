/**
 * lib/subAgentBreadcrumbs.ts — the sub-agent hierarchy label contract.
 *
 * Ported from `EliteaUI/src/[fsd]/features/chat/lib/helpers/
 * subAgentGrouping.helpers.js:393-461` (`computeBreadcrumbs`,
 * `selectRichestAgentPath`). One label rule serves the thinking panel and the
 * approval buckets, live and reloaded, so a customer sees the same
 * `Parent (1) ▸ Sub` everywhere:
 *
 * - tiers are joined with ` ▸ `;
 * - only the ROOT tier is numbered, and only when that root name repeats;
 * - backend `sibling_ordinal` orders the roots; the fallback is lexical
 *   identity order; the displayed rank is contiguous (1, 3 → 1, 2);
 * - context entries (paths seen elsewhere in the same response) take part in
 *   numbering without being labelled, so a later batch holding one paused
 *   sibling keeps its `(2)`.
 */
import type { AgentPathTier } from './executionHierarchy';

/** One labelled instance: its key and its ancestry, root first. */
export interface BreadcrumbEntry {
  readonly instanceKey: string;
  readonly agentPath: readonly AgentPathTier[];
}

/** Fixed parent scope for tier 0 (no real ancestor call id above the root). */
const ROOT_SCOPE = '__root__';

/** Separator between tiers — the reference's exact glyph. */
const BREADCRUMB_SEPARATOR = ' ▸ ';

function rootIdentity(root: AgentPathTier): string {
  return root.call_id || JSON.stringify([ROOT_SCOPE, root.name, root.sibling_ordinal]);
}

function compareTierEntries(
  [idA, tierA]: readonly [string, AgentPathTier],
  [idB, tierB]: readonly [string, AgentPathTier],
): number {
  const ordinalA = tierA.sibling_ordinal || Number.MAX_SAFE_INTEGER;
  const ordinalB = tierB.sibling_ordinal || Number.MAX_SAFE_INTEGER;
  return ordinalA - ordinalB || idA.localeCompare(idB);
}

function tierRankMap(group: Map<string, AgentPathTier>): Map<string, number> {
  const ordered = [...group.entries()].sort(compareTierEntries);
  return new Map(ordered.map(([identity], index) => [identity, index + 1]));
}

function rootOrdinals(entries: readonly BreadcrumbEntry[]): Map<string, Map<string, number>> {
  const rootsByName = new Map<string, Map<string, AgentPathTier>>();
  for (const { agentPath } of entries) {
    const root = agentPath[0];
    if (!root) continue;
    const roots = rootsByName.get(root.name) ?? new Map<string, AgentPathTier>();
    rootsByName.set(root.name, roots);
    const identity = rootIdentity(root);
    if (!roots.has(identity)) roots.set(identity, root);
  }
  const result = new Map<string, Map<string, number>>();
  rootsByName.forEach((roots, name) => {
    result.set(name, tierRankMap(roots));
  });
  return result;
}

function fanoutGroupKey(prefix: readonly AgentPathTier[], name: string): string {
  const scope = prefix.map((tier) => [tier.name, rootIdentity(tier)]);
  return JSON.stringify([scope, name]);
}

function isFanoutCallId(callId: unknown): callId is string {
  return typeof callId === 'string' && callId.startsWith('fo1_');
}

function fanoutChildOrdinals(entries: readonly BreadcrumbEntry[]): Map<string, Map<string, number>> {
  const groups = new Map<string, Map<string, AgentPathTier>>();
  for (const { agentPath } of entries) {
    for (let index = 1; index < agentPath.length; index += 1) {
      const tier = agentPath[index];
      if (!tier || !isFanoutCallId(tier.call_id)) continue;
      const key = fanoutGroupKey(agentPath.slice(0, index), tier.name);
      const group = groups.get(key) ?? new Map<string, AgentPathTier>();
      groups.set(key, group);
      if (!group.has(tier.call_id)) group.set(tier.call_id, tier);
    }
  }
  const result = new Map<string, Map<string, number>>();
  groups.forEach((group, key) => {
    result.set(key, tierRankMap(group));
  });
  return result;
}

function formatChildTier(
  tier: AgentPathTier,
  prefix: readonly AgentPathTier[],
  fanoutOrdinals: Map<string, Map<string, number>>,
): string {
  if (!isFanoutCallId(tier.call_id)) return tier.name;
  const ranks = fanoutOrdinals.get(fanoutGroupKey(prefix, tier.name));
  if (!ranks || ranks.size <= 1) return tier.name;
  const rank = ranks.get(tier.call_id) ?? 1;
  return `${tier.name} (${rank})`;
}

/** `instanceKey → label` for every entry with a non-empty path. */
export function computeBreadcrumbs(
  entries: readonly BreadcrumbEntry[],
  contextEntries: readonly BreadcrumbEntry[] = [],
): Map<string, string> {
  const allEntries = [...entries, ...contextEntries];
  const ordinals = rootOrdinals(allEntries);
  const fanoutOrdinals = fanoutChildOrdinals(allEntries);
  const result = new Map<string, string>();
  for (const { instanceKey, agentPath } of entries) {
    const root = agentPath[0];
    if (!root) continue;
    const roots = ordinals.get(root.name);
    const ordinal = roots?.get(rootIdentity(root)) ?? 1;
    const head = roots && roots.size > 1 ? `${root.name} (${ordinal})` : root.name;
    const tail = agentPath.slice(1).map((tier, offset) =>
      formatChildTier(tier, agentPath.slice(0, offset + 1), fanoutOrdinals),
    );
    result.set(instanceKey, [head, ...tail].join(BREADCRUMB_SEPARATOR));
  }
  return result;
}

function pathScore(path: readonly AgentPathTier[]): number {
  return path.reduce((total, tier) => total + 10 + (tier.call_id ? 2 : 0) + (tier.sibling_ordinal ? 1 : 0), 0);
}

/** The deepest, most fully identified path, independent of arrival order. */
export function selectRichestAgentPath(paths: readonly (readonly AgentPathTier[])[]): readonly AgentPathTier[] {
  return paths.reduce<readonly AgentPathTier[]>((best, candidate) => (pathScore(candidate) > pathScore(best) ? candidate : best), []);
}
