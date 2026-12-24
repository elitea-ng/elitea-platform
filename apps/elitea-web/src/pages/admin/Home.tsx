/**
 * Admin › Home (ADR-0059 decision 6, "Home" and the failure states; R3.3a,
 * issue 2533): the index of the console under the six-area navigation.
 *
 *  - One card per area the capability document opens, listing the items it
 *    opens there.
 *  - The queues that wait for the caller, with their counts: App requests,
 *    Connector requests and Delegations awaiting review. A queue shows only
 *    when the document gives its item at `write`: a caller who can read a
 *    queue but not decide it has nothing waiting for them. The level comes
 *    from the document, never from a permission name. Open high-severity
 *    security signals are alerts, not decisions: they show at `read`.
 *
 * Each count is the total the queue's own list route already returns; Home
 * adds no count route. A count that is loading or could not be read says so
 * and is never shown as zero: failure must not read as an empty queue.
 *
 * Below the cards: the line "Some pages need another role"
 * (`./HomeMissingPages`) and "First steps" (`./HomeFirstSteps`), issue 4616.
 *
 * `./AdminConsoleOutlet` decides that the index is Home: a caller with one
 * area lands on it instead, and a caller with none sees
 * `AdminConsoleNoAccess` below.
 *
 * Break-glass on Home (R3.3b, issue 2612, `./HomeBreakGlass`): the active
 * elevation of the session, the caller's own request in each state with
 * "Request elevation", and three more queues: requests to approve, reviews
 * that wait for the caller, and the open revert list. Each break-glass queue
 * shows only to a caller who can act on it: the item at `write` AND the
 * served permission list holding the permission that acts (approve, review,
 * manage); an unknown list shows none. Who may review is the server's (the
 * queue route reads the reviewers recorded when each elevation ended). A
 * caller whose console is Break-glass alone gets the request form as Home
 * (`./adminHomeRequest`).
 */
import type { ReactNode } from 'react';

import { Link as RouterLink } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';
import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { AdminSupportContact } from './AdminItemAccessDenied';
import type { AdminConsoleNavArea, ConsoleItemLevel } from './adminConsoleAreas';
import { homeIsTheRequest } from './adminHomeRequest';
import { ADMIN_ITEM } from './adminItemIds';
import { BREAK_GLASS_ACTION, useConsoleActionAccess, type ConsoleActionAccess } from './breakGlassPermissions';
import { HomeElevation, HomeEmergencyRequest, HomeOwnRequest } from './HomeBreakGlass';
import { HomeFirstSteps } from './HomeFirstSteps';
import { HomeMissingPages } from './HomeMissingPages';
import { useAdminAppRequests } from './api/adminAppRequestsApi';
import { usePendingElevationRequests } from './api/adminBreakGlassApi';
import { useElevationReverts, useElevationReviewQueue } from './api/adminBreakGlassReviewApi';
import { useAdminConnectorRequestCount } from './api/adminConnectorRequestsApi';
import { useDelegationReview } from './api/adminDelegationReviewApi';
import { useSecuritySignalAggregates } from './api/adminSecuritySignalsApi';

export interface AdminHomeProps {
  /** The areas the document opens, as the navigation shows them. */
  readonly areas: readonly AdminConsoleNavArea[];
  readonly itemLevel: ConsoleItemLevel;
}

interface QueueCount {
  /** `undefined` while the count is unknown. */
  readonly count: number | undefined;
  readonly failed: boolean;
}

function useAppRequestsCount(): QueueCount {
  const query = useAdminAppRequests({ limit: 1, offset: 0, status: 'pending' });
  return { count: query.data?.total, failed: query.isError };
}

function useConnectorRequestsCount(): QueueCount {
  const query = useAdminConnectorRequestCount('submitted');
  return { count: query.data, failed: query.isError };
}

/** Pending grants and grants whose callee changed after approval: both wait for a review. */
function useDelegationsCount(): QueueCount {
  const query = useDelegationReview();
  return { count: query.data === undefined ? undefined : query.data.pending + query.data.stale, failed: query.isError };
}

/** The high and critical signals nobody has reviewed: the overview's own count, read once. */
function useSecuritySignalsCount(): QueueCount {
  const query = useSecuritySignalAggregates();
  return { count: query.data?.open_high_severity, failed: query.isError };
}

/** The requests that wait for the caller's answer; Home reads the queue once, without the page's poll. */
function useElevationApprovalsCount(): QueueCount {
  const query = usePendingElevationRequests(true, false);
  return { count: query.data?.total, failed: query.isError };
}

function useElevationReviewsCount(): QueueCount {
  const query = useElevationReviewQueue(true);
  return { count: query.data?.total, failed: query.isError };
}

function useElevationRevertsCount(): QueueCount {
  const query = useElevationReverts(true, true);
  return { count: query.data?.total, failed: query.isError };
}

interface QueueDefinition {
  /** The queue's own id, for its test hooks; the item id when the item has one queue. */
  readonly id: string;
  readonly itemId: string;
  /** What the item must open at: a queue of decisions needs `write`, one of alerts only `read`. Default `write`. */
  readonly needs?: 'read' | 'write';
  /** Whether the caller holds what the queue needs, when the item opens for more than that. */
  readonly holds?: (access: ConsoleActionAccess) => boolean;
  readonly path: string;
  readonly label: () => string;
  readonly useCount: () => QueueCount;
}

const QUEUES: readonly QueueDefinition[] = [
  {
    id: 'app-requests',
    itemId: 'app-requests',
    path: '/app-requests',
    label: () => t('pages.admin.home.queue.accessRequests', 'App and project requests awaiting a decision'),
    useCount: useAppRequestsCount,
  },
  {
    id: 'connector-requests',
    itemId: 'connector-requests',
    path: '/connector-requests',
    label: () => t('pages.admin.home.queue.connectorRequests', 'Connector requests awaiting a decision'),
    useCount: useConnectorRequestsCount,
  },
  {
    id: 'delegation-review',
    itemId: 'delegation-review',
    path: '/delegation-review',
    label: () => t('pages.admin.home.queue.delegations', 'Delegations awaiting review'),
    useCount: useDelegationsCount,
  },
  {
    id: 'security-signals',
    itemId: 'security-signals',
    needs: 'read',
    path: SECURITY_SIGNALS_CONSOLE.path,
    label: () => t('pages.admin.home.queue.securitySignals', 'Open high-severity security signals'),
    useCount: useSecuritySignalsCount,
  },
  {
    id: 'break-glass-approvals',
    itemId: ADMIN_ITEM.breakGlass,
    holds: (access) => access.holds(BREAK_GLASS_ACTION.approve),
    path: '/security/break-glass',
    label: () => t('pages.admin.home.queue.elevationApprovals', 'Elevation requests awaiting your answer'),
    useCount: useElevationApprovalsCount,
  },
  {
    id: 'break-glass-reviews',
    itemId: ADMIN_ITEM.breakGlass,
    holds: (access) => access.holds(BREAK_GLASS_ACTION.review),
    path: '/security/break-glass',
    label: () => t('pages.admin.home.queue.elevationReviews', 'Elevations awaiting your review'),
    useCount: useElevationReviewsCount,
  },
  {
    id: 'break-glass-reverts',
    itemId: ADMIN_ITEM.breakGlass,
    holds: (access) => access.holds(BREAK_GLASS_ACTION.manage),
    path: '/security/break-glass',
    label: () => t('pages.admin.home.queue.elevationReverts', 'Changes to revert after an unauthorized elevation'),
    useCount: useElevationRevertsCount,
  },
];

/** A queue the caller can act on: its item at the level it needs, and what it needs held. */
function actsOn(queue: QueueDefinition, itemLevel: ConsoleItemLevel, access: ConsoleActionAccess): boolean {
  const level = itemLevel(queue.itemId);
  const opens = queue.needs === 'read' ? level === 'read' || level === 'write' : level === 'write';
  return opens && (queue.holds?.(access) ?? true);
}

const cardSx = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: '0.5rem',
  padding: '1rem',
  borderRadius: theme.vars.shape.radiusMd,
  border: `0.0625rem solid ${theme.vars.palette.border.lines}`,
  background: theme.vars.palette.background.secondary,
});

function countText({ count, failed }: QueueCount): string {
  if (failed) return t('pages.admin.home.queue.failed', 'Could not be read');
  if (count === undefined) return t('pages.admin.home.queue.loading', 'Counting…');
  return String(count);
}

function QueueCard({ queue }: { readonly queue: QueueDefinition }): ReactNode {
  const state = queue.useCount();
  const label = queue.label();
  return (
    <Box component="li" sx={cardSx} data-testid={`admin-home-queue-${queue.id}`}>
      <Typography
        variant="headingSmall"
        component="p"
        sx={{ margin: 0 }}
        data-testid={`admin-home-queue-count-${queue.id}`}
        data-count={state.count ?? ''}
      >
        {countText(state)}
      </Typography>
      <Link component={RouterLink} to={queue.path} variant="bodyMedium">
        {label}
      </Link>
    </Box>
  );
}

function AreaCard({ area }: { readonly area: AdminConsoleNavArea }): ReactNode {
  const headingId = `admin-home-area-label-${area.id}`;
  return (
    <Box component="section" aria-labelledby={headingId} sx={cardSx} data-testid={`admin-home-area-${area.id}`}>
      <Typography id={headingId} variant="headingSmall" component="h2" sx={{ margin: 0 }}>
        {area.label}
      </Typography>
      <Box component="ul" sx={{ margin: 0, paddingInlineStart: '1.25rem', display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
        {area.items.map((entry) => (
          <li key={entry.id}>
            <Link component={RouterLink} to={entry.path} variant="bodyMedium" data-testid={`admin-home-item-${entry.id}`}>
              {entry.label}
            </Link>
          </li>
        ))}
      </Box>
    </Box>
  );
}

const gridSx = {
  display: 'grid',
  gridTemplateColumns: 'repeat(auto-fill, minmax(16rem, 1fr))',
  gap: '1rem',
  margin: 0,
  padding: 0,
  listStyle: 'none',
} as const;

/** The page frame, the same for both layouts. */
const pageSx = { padding: '1rem 1.5rem', gap: '1rem' } as const;

export function AdminHome({ areas, itemLevel }: AdminHomeProps): ReactNode {
  const access = useConsoleActionAccess();
  if (homeIsTheRequest(areas, access)) {
    return (
      <DrawerPage sx={pageSx} data-testid="admin-home">
        <Typography variant="headingLarge" component="h1" sx={{ margin: 0 }}>
          {t('pages.admin.home.title', 'Home')}
        </Typography>
        <HomeElevation />
        <HomeEmergencyRequest />
      </DrawerPage>
    );
  }
  const queues = QUEUES.filter((queue) => actsOn(queue, itemLevel, access));
  const asks = itemLevel(ADMIN_ITEM.breakGlass) === 'write' && access.holds(BREAK_GLASS_ACTION.request);
  return (
    <DrawerPage sx={pageSx} data-testid="admin-home">
      <Typography variant="headingLarge" component="h1" sx={{ margin: 0 }}>
        {t('pages.admin.home.title', 'Home')}
      </Typography>
      <HomeElevation />
      {asks ? <HomeOwnRequest /> : null}
      {queues.length === 0 ? null : (
        <Box component="section" aria-labelledby="admin-home-queues-label" sx={{ display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
          <Typography id="admin-home-queues-label" variant="headingMedium" component="h2" sx={{ margin: 0 }}>
            {t('pages.admin.home.queues', 'Waiting for you')}
          </Typography>
          <Box component="ul" sx={gridSx} data-testid="admin-home-queues">
            {queues.map((queue) => (
              <QueueCard key={queue.id} queue={queue} />
            ))}
          </Box>
        </Box>
      )}
      <Box sx={gridSx} data-testid="admin-home-areas">
        {areas.map((area) => (
          <AreaCard key={area.id} area={area} />
        ))}
      </Box>
      <HomeMissingPages areas={areas} />
      <HomeFirstSteps itemLevel={itemLevel} />
    </DrawerPage>
  );
}

/**
 * The page of a caller whose document opens no area (decision 6, failure
 * states): it says so and whom to ask, the deployment's IT support line of
 * R3.2. It names no administrator, and the layout shows no navigation beside
 * it: there is nothing to navigate to.
 */
export function AdminConsoleNoAccess(): ReactNode {
  return (
    <DrawerPage sx={{ padding: '1rem 1.5rem', gap: '0.75rem' }} data-testid="admin-no-access">
      <Typography variant="headingLarge" component="h1" sx={{ margin: 0 }}>
        {t('pages.admin.noAccess.title', 'You have no administration access')}
      </Typography>
      <Typography component="p" variant="bodyMedium" sx={(theme: Theme) => ({ color: theme.vars.palette.text.secondary, margin: 0 })}>
        {t(
          'pages.admin.noAccess.explanation',
          'Your administration roles open no part of this console. The server refuses its pages and changes for you.',
        )}
      </Typography>
      <AdminSupportContact
        lead={t('pages.admin.noAccess.askSupport', 'To ask for administration access, contact your IT support:')}
        fallback={t(
          'pages.admin.noAccess.askFallback',
          'To ask for administration access, contact the people who manage this deployment.',
        )}
      />
    </DrawerPage>
  );
}
