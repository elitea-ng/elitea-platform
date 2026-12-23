import { useQuery } from '@tanstack/react-query';

import { getMarketplaceOrigin } from '@/shared/api/generated/marketplace/marketplace';
import type { MarketplaceOrigin } from '@/shared/api/generated/model';
import { wireId, type AgentId } from '@elitea/client-core/ids';

/** The version-meta keys main writes when an agent is hired, installed or forked from the Marketplace. */
const ORIGIN_META_KEYS = ['origin_kind', 'origin_listing_id', 'parent_entity_id'] as const;

type VersionWithMeta = { readonly meta?: object | null | undefined };

/** Whether one version row carries a Marketplace origin key. */
function hasMarketplaceOriginMeta(version: VersionWithMeta | undefined): boolean {
  const meta = version?.meta as Record<string, unknown> | null | undefined;
  if (meta === null || meta === undefined) return false;
  return ORIGIN_META_KEYS.some((key) => meta[key] !== undefined && meta[key] !== null && meta[key] !== '');
}

/**
 * Where a hired agent came from (ADR-0051): the listing, the pinned version
 * and the states a banner reports.
 *
 * Asked only when ANY of the agent's versions carries an origin key in its
 * meta, the same rule main applies (`internal/marketplace/origin.go`'s
 * `GetOrigin` reads the first version that has `origin_listing_id`, else the
 * first with a fork's `parent_entity_id`). Not only the open version: a later
 * version may carry no origin keys while the agent still has an origin. For
 * any other agent main answers 404, and asking for every agent opened put a
 * 404 in the console for most of them (issue 3392). A 404 still reads as
 * "none" and is not retried.
 */
export function useMarketplaceOrigin(
  projectId: string | undefined,
  applicationId: AgentId | undefined,
  versions: readonly VersionWithMeta[],
): MarketplaceOrigin | undefined {
  const query = useQuery({
    queryKey: ['marketplace', 'origin', projectId, applicationId],
    queryFn: async ({ signal }) => {
      const envelope = await getMarketplaceOrigin(projectId ?? '', wireId(applicationId ?? 0), { signal });
      return envelope.data as MarketplaceOrigin;
    },
    enabled: projectId !== undefined && projectId !== '' && applicationId !== undefined && versions.some(hasMarketplaceOriginMeta),
    retry: false,
    staleTime: 30_000,
  });
  return query.data;
}

/** An installed agent: its definition is the listing version's snapshot and cannot be edited. */
function isInstalledOrigin(origin: MarketplaceOrigin | undefined): boolean {
  return origin?.mode === 'installed';
}

/**
 * Whether the definition is locked. The lock comes from the version row already
 * loaded (`meta.origin_kind`), so it holds while the origin query loads and when
 * that query fails: a failed read never unlocks an installed agent. The origin
 * answer locks too, for a row whose meta has not loaded yet.
 */
export function isDefinitionLocked(
  version: { readonly meta?: object | null | undefined } | undefined,
  origin: MarketplaceOrigin | undefined,
): boolean {
  const meta = version?.meta as Record<string, unknown> | null | undefined;
  return meta?.['origin_kind'] === 'installed' || isInstalledOrigin(origin);
}
