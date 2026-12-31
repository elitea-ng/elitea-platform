import type { MarketplaceRequirement, MarketplaceUpstreamReview, MarketplaceVersion } from '@/shared/api/generated/model';

import type { AgentCompareData, CompareDependency } from './compareVersions';

/**
 * Compare a fork with a public version: the data shaping behind
 * `ComparePublicVersionModal`.
 *
 * The public side comes from two reads that already exist: the upstream review
 * for the chosen version (its instructions, welcome message and conversation
 * starters) and the listing's version facts (the toolkits, skills and agents
 * the version needs). A listing snapshot keeps no ids of the publisher's
 * toolkits, so the attachments of both sides pair by kind and name.
 */

/** The public versions the picker offers: the ones the project can use, and the version the fork came from. */
export function offeredPublicVersions(
  versions: readonly MarketplaceVersion[],
  originVersionId: string | undefined,
): MarketplaceVersion[] {
  return versions.filter(
    (version) => version.id === originVersionId || (version.state !== 'yanked' && version.withdrawn !== true),
  );
}

function reviewValue(review: MarketplaceUpstreamReview | undefined, key: string): unknown {
  return review?.fields.find((field) => field.key === key)?.theirs;
}

function text(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

/** What a requirement is called: a skill or an agent by its own name, a toolkit by the name its publisher gave it. */
function requirementName(requirement: MarketplaceRequirement): string {
  return requirement.kind === 'skill' || requirement.kind === 'agent' ? requirement.type : requirement.name;
}

function pairable(dependency: CompareDependency): CompareDependency {
  // A pipeline is an agent in a listing; "keep ready" is not part of a snapshot.
  const entityType = dependency.entityType === 'pipeline' ? 'agent' : dependency.entityType;
  return { id: dependency.name, name: dependency.name, entityType, keepReady: false };
}

/** The fork side, shaped so that its attachments pair with a listing version's by kind and name. */
export function forkSideForPublicCompare(data: AgentCompareData): AgentCompareData {
  return { ...data, tools: data.tools.map(pairable), keepReadyModules: [] };
}

/** The public side from the review of one version and the facts of that version in the listing. */
export function publicSideData(
  review: MarketplaceUpstreamReview | undefined,
  version: MarketplaceVersion | undefined,
): AgentCompareData {
  const starters = reviewValue(review, 'conversation_starters');
  const items = version?.requirements.items ?? [];
  return {
    instructions: text(reviewValue(review, 'instructions')),
    welcomeMessage: text(reviewValue(review, 'welcome_message')),
    conversationStarters: Array.isArray(starters) ? starters.filter((entry): entry is string => typeof entry === 'string') : [],
    tools: items.map((item) => {
      const name = requirementName(item);
      return { id: name, name, entityType: item.kind, keepReady: false };
    }),
    keepReadyModules: [],
  };
}
