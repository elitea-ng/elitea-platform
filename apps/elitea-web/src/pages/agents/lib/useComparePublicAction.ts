import { useApplicationsStore } from '@/features/agents';
import type { ApplicationDetail } from '@/shared/api/generated/model';

import { useMarketplaceOrigin } from './useMarketplaceOrigin';

/**
 * #4974 — the ⋮ menu's "Compare to public version", given for a fork of a
 * Marketplace listing and for nothing else. An installed agent is upgraded,
 * not forked, and an agent with no origin has no public version to compare.
 */
export function useComparePublicAction(
  projectId: string | undefined,
  applicationId: string | undefined,
  detail: ApplicationDetail | undefined,
): { readonly onComparePublic: () => void } | undefined {
  const open = useApplicationsStore((state) => state.setComparePublicOpen);
  const origin = useMarketplaceOrigin(projectId, applicationId, detail?.versions ?? []);
  return origin?.mode === 'forked' ? { onComparePublic: () => open(true) } : undefined;
}
