/**
 * Console › Security › Break-glass (ADR-0059 decision 5, "Path 1"; decision 6,
 * "Break-glass on screen"; R3.10a, issue 2541).
 *
 * The pages:
 *
 *  - `/security/break-glass`: the caller's own request (the form, the
 *    request that waits, the start step), the approval queue and, since
 *    R3.11 (issue 2542), the reviews that wait for the caller, the revert
 *    list and every elevation with its state. One review is at
 *    `/break-glass/reviews/$elevationId` (`./BreakGlassReview`).
 *  - `/break-glass/requests/$requestId`: ONE request, as the approver opens it
 *    from the request e-mail (`adminaccess.ElevationApprovalPath`). The URL is
 *    the e-mail's, so it stays stable. An approver may open it on a phone, so
 *    the page fits 390 pixels with no horizontal scroll (decision 9).
 *
 * Which halves a caller sees follows the actions of the capability document
 * (`./breakGlassPermissions`), as presentation only: when the document cannot
 * be read both halves show, and the server answers each call for itself. The server refuses an approval of the caller's own
 * request and every call of a caller without the permission.
 */
import type { ReactNode } from 'react';

import { Link as RouterLink, useRouterState } from '@tanstack/react-router';

import Alert from '@mui/material/Alert';
import LinearProgress from '@mui/material/LinearProgress';
import Link from '@mui/material/Link';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import { docsLink } from '@/shared/brand';
import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { ADMIN_ITEM } from './adminItemIds';
import { BreakGlassApprovalQueue } from './BreakGlassApprovalQueue';
import { BreakGlassElevationHistory, BreakGlassReviewQueue } from './BreakGlassElevations';
import { BreakGlassOwnRequest } from './BreakGlassOwnRequest';
import { BreakGlassRequestCard } from './BreakGlassRequestCard';
import { BreakGlassPolicy } from './BreakGlassPolicy';
import { BreakGlassRevertList } from './BreakGlassReverts';
import { BreakGlassSealedCredentials } from './BreakGlassSealedCredentials';
import { useKeptRows } from './breakGlassKeptRows';
import { BREAK_GLASS_ACTION, useConsoleActionAccess } from './breakGlassPermissions';
import { elevationFailureReason, useOwnElevationRequest, usePendingElevationRequests } from './api/adminBreakGlassApi';

const pageSx = { padding: { xs: 2, sm: 3 }, gap: 2 } as const;

/** The Break-glass page, where the request page links back to. */
const BREAK_GLASS_PATH: string = '/security/break-glass';

function Heading({ title }: { readonly title: string }) {
  return (
    <Typography variant="headingLarge" component="h1">
      {title}
    </Typography>
  );
}

/** What elevations left behind (R3.11): the reviews, the revert list and the history. */
function ElevationRecords({ canReview, canManage }: { readonly canReview: boolean; readonly canManage: boolean }) {
  // The history reads the elevation list, which needs its own permission; the
  // review queue opens on the review permission alone (issue 3191).
  const canList = useConsoleActionAccess().elevationListMayUse;
  return (
    <Stack spacing={2} data-testid="break-glass-records">
      {canReview ? <BreakGlassReviewQueue /> : null}
      {canManage ? <BreakGlassRevertList /> : null}
      {canList ? <BreakGlassElevationHistory /> : null}
    </Stack>
  );
}

/**
 * The reserved account, its sealed credentials and the policy: the one home
 * of what Access and Configuration link to (issue 4200). For a stated holder
 * of `access.breakglass.manage` only: the sealed list is audited on every
 * read, so an unknown document never reads it.
 */
function BreakGlassAccount(): ReactNode {
  return (
    <Stack spacing={2} data-testid="break-glass-account">
      <Typography variant="headingMedium" component="h2">
        {t('pages.admin.breakGlass.account.title', 'Reserved account and sealed credentials')}
      </Typography>
      <BreakGlassSealedCredentials />
      <BreakGlassPolicy />
    </Stack>
  );
}

function BreakGlassPage(): ReactNode {
  const { mayUse, holds } = useConsoleActionAccess();
  const canRequest = mayUse(BREAK_GLASS_ACTION.request);
  const canApprove = mayUse(BREAK_GLASS_ACTION.approve);
  const canReview = mayUse(BREAK_GLASS_ACTION.review);
  const canManage = mayUse(BREAK_GLASS_ACTION.manage);
  return (
    <DrawerPage sx={pageSx}>
      <Heading title={t('pages.admin.breakGlass.title', 'Break-glass')} />
      <Typography variant="bodySmall" color="role.text">
        {t(
          'pages.admin.breakGlass.description',
          'An elevation gives one browser session the permissions of an administrator role for a short time. A second person approves it, every use is announced, and someone else reviews it afterwards. If single sign-on is down and you cannot complete a request, use the sealed sign-in of the runbook.',
        )}{' '}
        <Link href={docsLink('deployment/break-glass-runbook')} target="_blank" rel="noopener">
          {t('pages.admin.breakGlass.runbook', 'Break-glass runbook')}
        </Link>
      </Typography>
      <AdminViewOnlyNotice />
      {canRequest ? <BreakGlassOwnRequest /> : null}
      {canApprove ? <BreakGlassApprovalQueue withOwn={canRequest} /> : null}
      {canReview || canManage ? <ElevationRecords canReview={canReview} canManage={canManage} /> : null}
      {holds(BREAK_GLASS_ACTION.manage) ? <BreakGlassAccount /> : null}
      {canRequest || canApprove || canReview || canManage ? null : (
        <Alert severity="info" data-testid="break-glass-nothing">
          {t('pages.admin.breakGlass.nothingAtAll', 'Your roles open this page but no part of break-glass.')}
        </Alert>
      )}
    </DrawerPage>
  );
}

export function AdminBreakGlass(): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.breakGlass}>
      <BreakGlassPage />
    </AdminWritable>
  );
}

/* ── one request, from the request e-mail ──────────────────────────────── */

/** The request of the link, when the caller can read it: their own one or one that waits for them. */
function useLinkedRequest(requestId: string) {
  const { mayUse, pending: accessPending } = useConsoleActionAccess();
  const canApprove = mayUse(BREAK_GLASS_ACTION.approve);
  const pending = usePendingElevationRequests(canApprove);
  const mine = useOwnElevationRequest(mayUse(BREAK_GLASS_ACTION.request));
  const own = mine.data?.request?.id === requestId ? mine.data.request : undefined;
  const waiting = pending.data?.rows.find((row) => row.id === requestId);
  const found = own?.state === 'requested' ? { row: own, own: true } : waiting && { row: waiting, own: false };
  // Kept while the page is open, so an answer given here stays on screen.
  const [kept] = useKeptRows(found === undefined ? [] : [found]);
  return {
    own,
    kept,
    pending,
    // Until the document answers, no query has run: "gone" would be a guess.
    loading: accessPending || (canApprove && pending.isPending) || mine.isLoading,
  };
}

function OneRequest({ requestId }: { readonly requestId: string }): ReactNode {
  const { own, kept, pending, loading } = useLinkedRequest(requestId);
  // The caller's own request past its answer: its step (start, active, outcome).
  if (own !== undefined && own.state !== 'requested') return <BreakGlassOwnRequest />;
  if (kept !== undefined) {
    return (
      <BreakGlassRequestCard
        request={kept.row}
        own={kept.own}
        gone={kept.gone}
        approvalLevel={kept.own ? undefined : pending.data?.approval_level}
      />
    );
  }
  if (loading) return <LinearProgress />;
  if (pending.isError) {
    return (
      <Alert severity="error" data-testid="break-glass-queue-error">
        {elevationFailureReason(pending.error)}
      </Alert>
    );
  }
  return (
    <Alert severity="info" data-testid="break-glass-request-gone">
      {t(
        'pages.admin.breakGlass.requestPage.gone',
        'This request no longer waits for an answer: somebody answered it, or it expired.',
      )}
    </Alert>
  );
}

function BreakGlassRequestPage(): ReactNode {
  // The route's one parameter (`router.tsx`): the request id of the e-mail link.
  const requestId = useRouterState({
    select: (state) => (state.matches.at(-1)?.params as { readonly requestId?: string } | undefined)?.requestId,
  });
  return (
    <DrawerPage sx={pageSx}>
      <Heading title={t('pages.admin.breakGlass.requestPage.title', 'Break-glass request')} />
      <AdminViewOnlyNotice />
      <Stack spacing={2}>
        {requestId === undefined ? null : <OneRequest requestId={requestId} />}
        <Link component={RouterLink} to={BREAK_GLASS_PATH} data-testid="break-glass-all-requests">
          {t('pages.admin.breakGlass.requestPage.all', 'All break-glass requests')}
        </Link>
      </Stack>
    </DrawerPage>
  );
}

export function AdminBreakGlassRequest(): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.breakGlass}>
      <BreakGlassRequestPage />
    </AdminWritable>
  );
}
