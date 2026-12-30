import { useCallback, useMemo, useState } from 'react';

import { useNavigate } from '@tanstack/react-router';

import { getApplication } from '@/shared/api/generated/applications/applications';
import type { Application } from '@/shared/api/generated/model';
import { usePublicProjectId } from '@/shared/lib/hooks/usePublicProjectId';
import { t } from '@/shared/i18n';
import { useSelectedProject } from '@/widgets/app-shell';
import { useProjectOptions } from '@/widgets/sidebar';

import { findListingIdByEntity } from '@/pages/marketplace/legacyLink';

import { resolveForkSource, type ForkSource, type ForkSourceReason } from './forkSource';

/** The "Forked from" part of a list row: a link, or the words with the reason that there is no link. */
export interface ForkedFromLink {
  readonly onClick: () => void;
  readonly unavailableReason?: string;
}

/** Which kind of entity the list shows: it decides the route that the link opens. */
export type ForkListKind = 'agents' | 'pipelines';

/** The words of a reason, as the tooltip of the row. */
export function forkReasonText(reason: ForkSourceReason): string {
  switch (reason) {
    case 'no-access':
      return t('pages.agents.forkSource.noAccess', 'You are not a member of the project of the original, so the link is off.');
    case 'deleted':
      return t('pages.agents.forkSource.deleted', 'The original was deleted, so the link is off.');
    case 'unlisted':
      return t('pages.agents.forkSource.unlisted', 'The original is no longer in the Agent Hub, so the link is off.');
  }
}

const HTTP_NOT_FOUND = 404;
const HTTP_FORBIDDEN = 403;

/** The HTTP status of a failed call of the generated client, or undefined. */
function statusOf(error: unknown): number | undefined {
  const failure = (error as { readonly failure?: { readonly status?: unknown } } | null)?.failure;
  return typeof failure?.status === 'number' ? failure.status : undefined;
}

/** Why the source agent cannot be opened (the server says it is gone, or that the person may not read it), or undefined when it can. Other failures keep the link. */
async function sourceGoneReason(source: Extract<ForkSource, { readonly kind: 'agent' }>): Promise<ForkSourceReason | undefined> {
  try {
    await getApplication(source.projectId, source.agentId);
  } catch (error) {
    const status = statusOf(error);
    if (status === HTTP_NOT_FOUND) return 'deleted';
    if (status === HTTP_FORBIDDEN) return 'no-access';
  }
  return undefined;
}

function rowKey(application: Application): string {
  return application.id;
}

/**
 * The "Forked from" links of a list of agents or pipelines (#4972).
 *
 * A source in another project opens in that project (the project is selected
 * first), a source from the Agent Hub opens its Marketplace listing. When the
 * person is not a member of the source project, the row says so from the start.
 * When the source is gone (deleted, or no longer listed), the click finds out,
 * and the row shows the words with the reason and keeps no link.
 */
export function useForkSourceLinks(currentProjectId: string | undefined, kind: ForkListKind): (application: Application) => ForkedFromLink | undefined {
  const navigate = useNavigate();
  const { selectProject } = useSelectedProject();
  const publicProjectId = usePublicProjectId();
  const { projects, isLoading, isError } = useProjectOptions(publicProjectId);
  const [gone, setGone] = useState<Readonly<Record<string, ForkSourceReason>>>({});
  const memberProjectIds = useMemo(() => (isLoading || isError ? undefined : projects.map((project) => String(project.id))), [isLoading, isError, projects]);

  const open = useCallback(
    async (application: Application, source: ForkSource): Promise<void> => {
      const markGone = (reason: ForkSourceReason): void => setGone((previous) => ({ ...previous, [rowKey(application)]: reason }));
      if (source.kind === 'listing') {
        void navigate({ to: '/marketplace/$kind/$listingId', params: { kind: 'agents', listingId: source.listingId } });
        return;
      }
      if (source.kind === 'catalog') {
        try {
          const listingId = await findListingIdByEntity(currentProjectId ?? '', source.entityId);
          if (listingId === null) markGone('unlisted');
          else void navigate({ to: '/marketplace/$kind/$listingId', params: { kind: 'agents', listingId } });
        } catch {
          // The lookup failed: the link stays, and the next click asks again.
        }
        return;
      }
      if (source.kind !== 'agent') return;
      const reason = await sourceGoneReason(source);
      if (reason !== undefined) {
        markGone(reason);
        return;
      }
      if (!source.sameProject) {
        const project = projects.find((candidate) => String(candidate.id) === source.projectId);
        selectProject(source.projectId, project?.name ?? '');
      }
      // Always the "all" tab: the source may not show under the tab of the fork's own row.
      if (kind === 'pipelines') void navigate({ to: '/pipelines/$tab/$agentId', params: { tab: 'all', agentId: source.agentId } });
      else void navigate({ to: '/agents/$tab/$agentId', params: { tab: 'all', agentId: source.agentId } });
    },
    [currentProjectId, kind, navigate, projects, selectProject],
  );

  return useCallback(
    (application: Application): ForkedFromLink | undefined => {
      if (!application.is_forked) return undefined;
      const source = resolveForkSource(application.meta, { currentProjectId, publicProjectId, memberProjectIds });
      if (source === undefined) return undefined;
      const reason = source.kind === 'unavailable' ? source.reason : gone[rowKey(application)];
      if (reason !== undefined) return { onClick: noop, unavailableReason: forkReasonText(reason) };
      return { onClick: () => void open(application, source) };
    },
    [currentProjectId, publicProjectId, gone, open, memberProjectIds],
  );
}

function noop(): void {
  // A row without a link has nothing to do.
}
