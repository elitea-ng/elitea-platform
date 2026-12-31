import { useCallback, useMemo, useRef, useState } from 'react';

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
  /** The click is checking that the original is there: the row shows it, and a second click does nothing. */
  readonly busy?: boolean;
}

/** Which kind of entity the list shows: it decides the route that the link opens. */
export type ForkListKind = 'agents' | 'pipelines';

/** The words of a reason, as the tooltip of the row. */
function forkReasonText(reason: ForkSourceReason): string {
  switch (reason) {
    case 'no-access':
      return t('pages.agents.forkSource.noAccess', 'You are not a member of the project of the original, so the link is off.');
    case 'deleted':
      return t('pages.agents.forkSource.deleted', 'The original was deleted, so the link is off.');
    case 'unlisted':
      return t('pages.agents.forkSource.unlisted', 'The original is no longer in the Marketplace, so the link is off.');
  }
}

const HTTP_NOT_FOUND = 404;
const HTTP_FORBIDDEN = 403;

/** The HTTP status of a failed call of the generated client, or undefined. */
function statusOf(error: unknown): number | undefined {
  const failure = (error as { readonly failure?: { readonly status?: unknown } } | null)?.failure;
  return typeof failure?.status === 'number' ? failure.status : undefined;
}

/** The check failed for a reason other than "gone" or "no access" (the network, the server): the click stays where it is, and the next click tries again. */
const CHECK_FAILED = 'check-failed';

/**
 * Whether the source agent can be opened: undefined when it can, the reason when the server says it is gone or that
 * the person may not read it, `CHECK_FAILED` for any other failure. The click runs this before it navigates, so a
 * source that cannot be read never ends in an error page.
 */
async function sourceGoneReason(source: Extract<ForkSource, { readonly kind: 'agent' }>): Promise<ForkSourceReason | typeof CHECK_FAILED | undefined> {
  try {
    await getApplication(source.projectId, source.agentId);
  } catch (error) {
    const status = statusOf(error);
    if (status === HTTP_NOT_FOUND) return 'deleted';
    if (status === HTTP_FORBIDDEN) return 'no-access';
    return CHECK_FAILED;
  }
  return undefined;
}

/** Opens the listing of a published source found by its agent id, or marks the row "no longer in the Marketplace". A failed lookup keeps the link: the next click asks again. */
async function openCatalogListing(
  entityId: string,
  projectId: string,
  navigate: ReturnType<typeof useNavigate>,
  markGone: (reason: ForkSourceReason) => void,
): Promise<void> {
  try {
    const listingId = await findListingIdByEntity(projectId, entityId);
    if (listingId === null) markGone('unlisted');
    else void navigate({ to: '/marketplace/$kind/$listingId', params: { kind: 'agents', listingId } });
  } catch {
    // The lookup failed: nothing changes.
  }
}

function rowKey(application: Application): string {
  return application.id;
}

/**
 * The "Forked from" links of a list of agents or pipelines (#4972).
 *
 * A source in another project opens in that project (the project is selected
 * first), a source from the Marketplace opens its Marketplace listing. When the
 * person is not a member of the source project, the row says so from the start.
 * When the source is gone (deleted, or no longer listed), the click finds out,
 * and the row shows the words with the reason and keeps no link.
 */
export function useForkSourceLinks(currentProjectId: string | undefined, kind: ForkListKind): (application: Application) => ForkedFromLink | undefined {
  const navigate = useNavigate();
  const { selectProject } = useSelectedProject();
  const publicProjectId = usePublicProjectId();
  const { projects, isLoading, isError } = useProjectOptions(publicProjectId);
  const [opening, setOpening] = useState<string | undefined>(undefined);
  const inFlight = useRef(false);
  const [gone, setGone] = useState<Readonly<Record<string, ForkSourceReason>>>({});
  // An empty list is "not known yet" (the query waits for the public project id), never "a member of nothing": a person always has a project.
  const memberProjectIds = useMemo(() => (isLoading || isError || projects.length === 0 ? undefined : projects.map((project) => String(project.id))), [isLoading, isError, projects]);

  const openSource = useCallback(
    async (application: Application, source: ForkSource): Promise<void> => {
      const markGone = (reason: ForkSourceReason): void => setGone((previous) => ({ ...previous, [rowKey(application)]: reason }));
      if (source.kind === 'listing') {
        void navigate({ to: '/marketplace/$kind/$listingId', params: { kind: 'agents', listingId: source.listingId } });
        return;
      }
      if (source.kind === 'catalog') {
        await openCatalogListing(source.entityId, currentProjectId ?? '', navigate, markGone);
        return;
      }
      if (source.kind !== 'agent') return;
      const reason = await sourceGoneReason(source);
      if (reason === CHECK_FAILED) return;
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

  const open = useCallback(
    async (application: Application, source: ForkSource): Promise<void> => {
      // One check at a time: a second click while the first one runs does nothing.
      if (inFlight.current) return;
      inFlight.current = true;
      setOpening(rowKey(application));
      try {
        await openSource(application, source);
      } finally {
        inFlight.current = false;
        setOpening(undefined);
      }
    },
    [openSource],
  );

  return useCallback(
    (application: Application): ForkedFromLink | undefined => {
      if (!application.is_forked) return undefined;
      const source = resolveForkSource(application.meta, { currentProjectId, publicProjectId, memberProjectIds });
      if (source === undefined) return undefined;
      const reason = source.kind === 'unavailable' ? source.reason : gone[rowKey(application)];
      if (reason !== undefined) return { onClick: noop, unavailableReason: forkReasonText(reason) };
      return { onClick: () => void open(application, source), busy: opening === rowKey(application) };
    },
    [currentProjectId, publicProjectId, gone, open, opening, memberProjectIds],
  );
}

function noop(): void {
  // A row without a link has nothing to do.
}
