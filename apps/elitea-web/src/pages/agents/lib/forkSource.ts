import { parseObjectId } from '@elitea/client-core/ids';

/**
 * Where the "Forked from" link of a fork goes (#4972).
 *
 * The version meta of a fork names its source with two keys: `parent_entity_id`
 * and `parent_project_id`. The id is an id in THAT project, so it opens nothing
 * in the project the person works in, unless both are the same project. A fork
 * from the Marketplace names the public project, and a hire also writes
 * `origin_listing_id`, the page of the listing.
 */
export type ForkSource =
  /** The source is in the project of the person: open it there. */
  | { readonly kind: 'agent'; readonly projectId: string; readonly agentId: string; readonly sameProject: boolean }
  /** The source is a published agent and its listing is known: open the Marketplace page. */
  | { readonly kind: 'listing'; readonly listingId: string }
  /** The source is in the Marketplace, and the listing is found by the id of the published agent when the link is opened. */
  | { readonly kind: 'catalog'; readonly entityId: string }
  /** The link would be dead. The row shows the words, with the reason. */
  | { readonly kind: 'unavailable'; readonly reason: ForkSourceReason };

/** Why a fork has no link. */
export type ForkSourceReason = 'no-access' | 'deleted' | 'unlisted';

/** What the resolver reads: the ids of the person's situation. `memberProjectIds` is undefined until the list of projects is known. */
export interface ForkSourceContext {
  readonly currentProjectId: string | undefined;
  readonly publicProjectId: string;
  readonly memberProjectIds: readonly string[] | undefined;
}

/** The Marketplace listing id of a hire, or undefined. */
function listingIdOf(meta: Record<string, unknown>): string | undefined {
  return parseObjectId(meta['origin_listing_id']) ?? undefined;
}

/** The source of a fork from the version meta the list row carries, or undefined when the row is not a fork. */
export function resolveForkSource(meta: Record<string, unknown> | null | undefined, context: ForkSourceContext): ForkSource | undefined {
  if (meta === null || meta === undefined) return undefined;
  const entityId = parseObjectId(meta['parent_entity_id']);
  if (entityId === null) return undefined;
  // A row from before the project id was written names the project of the person.
  const projectId = parseObjectId(meta['parent_project_id']) ?? context.currentProjectId;
  if (projectId === undefined) return undefined;

  if (context.publicProjectId !== '' && projectId === context.publicProjectId) {
    const listingId = listingIdOf(meta);
    return listingId === undefined ? { kind: 'catalog', entityId } : { kind: 'listing', listingId };
  }
  const sameProject = projectId === context.currentProjectId;
  if (!sameProject && context.memberProjectIds !== undefined && !context.memberProjectIds.includes(projectId)) {
    return { kind: 'unavailable', reason: 'no-access' };
  }
  return { kind: 'agent', projectId, agentId: entityId, sameProject };
}
