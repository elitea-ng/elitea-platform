/**
 * Break-glass on Home (ADR-0059 decision 6, "Home" and the failure states;
 * decision 5, "Path 1"; R3.3b, issue 2612).
 *
 *  - The active elevation of this session, from the capability document:
 *    its level and the time left, counted from the document's server time.
 *  - For a holder of `access.breakglass.request`, the caller's own request in
 *    each state: waiting (time left and the roles that can approve it, by
 *    role name, never a person), denied (with the reason code), expired
 *    unanswered, approved and not started (the start step, which asks for a
 *    fresh sign-in), and "Request elevation" otherwise. After a denial or an
 *    expiry it offers a new request.
 *  - For a caller whose console is Break-glass alone (`emergency_access`),
 *    Home IS the request form, with the sealed sign-in runbook for the case in
 *    which the identity provider is down and the form cannot complete.
 *
 * The three break-glass queues (approvals, reviews, revert list) are Home's
 * queue cards (`./Home`). Nothing here polls: the own request is read when
 * Home mounts, as the capability document is.
 */
import type { ReactNode } from 'react';

import { Link as RouterLink } from '@tanstack/react-router';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Link from '@mui/material/Link';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import type { AdminConsoleElevation, OwnElevationRequest } from '@/shared/api/generated/model';
import { docsLink } from '@/shared/brand';
import { t } from '@/shared/i18n';

import { AdminWritable } from './AdminWritable';
import { ADMIN_ITEM } from './adminItemIds';
import {
  BreakGlassOwnActive,
  BreakGlassOwnOutcome,
  BreakGlassOwnRequest,
  BreakGlassOwnWaiting,
} from './BreakGlassOwnRequest';
import { BreakGlassStartStep } from './BreakGlassStartStep';
import { elevationFailureReason, useOwnElevationRequest } from './api/adminBreakGlassApi';
import { useAdminConsole } from './api/adminConsoleApi';
import { elevationLevelLabel, formatTimeLeft } from './breakGlassCopy';

/** The Break-glass page: the request form, the queue and the reviews. */
const BREAK_GLASS_PATH = '/security/break-glass';

/** The sealed sign-in of the runbook: the way in when the identity provider is down. */
const SEALED_SIGN_IN_DOC = 'deployment/break-glass-runbook#sign-in-with-a-sealed-credential';

/** Home's card (`./Home`): the same frame as the area and queue cards. */
const cardSx = (theme: Theme) => ({
  padding: theme.spacing(2),
  borderRadius: theme.vars.shape.radiusMd,
  border: `0.0625rem solid ${theme.vars.palette.role.border}`,
  background: theme.vars.palette.background.secondary,
});

/** Seconds from the document's server time to the expiry; never below zero. */
function secondsLeftAtRead(elevation: AdminConsoleElevation): number {
  const left = (Date.parse(elevation.expires_at) - Date.parse(elevation.server_time)) / 1000;
  return Number.isNaN(left) ? 0 : Math.max(0, Math.floor(left));
}

/** The active elevation of this session; nothing when there is none. */
export function HomeElevation(): ReactNode {
  const { elevation } = useAdminConsole();
  if (elevation === null || elevation === undefined) return null;
  return (
    <Alert severity="warning" data-testid="admin-home-elevation">
      {t(
        'pages.admin.home.elevation',
        'This session holds a break-glass elevation at the {{level}} level: {{left}} left. End it from the banner when you are done.',
        { level: elevationLevelLabel(elevation.level), left: formatTimeLeft(secondsLeftAtRead(elevation)) },
      )}
    </Alert>
  );
}

function RequestLink({ label }: { readonly label: string }) {
  return (
    <Box>
      <Button
        component={RouterLink}
        to={BREAK_GLASS_PATH}
        variant="elitea"
        color="primary"
        size="small"
        data-testid="admin-home-request-elevation">
        {label}
      </Button>
    </Box>
  );
}

function OwnStep({ mine }: { readonly mine: OwnElevationRequest }): ReactNode {
  const { request } = mine;
  if (request === null) return <RequestLink label={t('pages.admin.breakGlass.form.submit', 'Request elevation')} />;
  switch (request.state) {
    case 'requested':
      return <BreakGlassOwnWaiting request={request} roles={mine.approving_roles} />;
    case 'approved':
      return <BreakGlassStartStep request={request} />;
    case 'active':
      return <BreakGlassOwnActive request={request} />;
    case 'denied':
    case 'request_expired':
      return (
        <Stack spacing={1}>
          <BreakGlassOwnOutcome request={request} />
          <RequestLink label={t('pages.admin.home.newRequest', 'Make a new request')} />
        </Stack>
      );
    default:
      return <RequestLink label={t('pages.admin.breakGlass.form.submit', 'Request elevation')} />;
  }
}

/** The caller's own request on Home: its state, or "Request elevation". */
export function HomeOwnRequest(): ReactNode {
  const mine = useOwnElevationRequest(true);
  return (
    <AdminWritable itemId={ADMIN_ITEM.breakGlass}>
      <Stack spacing={1} component="section" sx={cardSx} data-testid="admin-home-own-request" data-state={mine.data?.request?.state ?? ''}>
        <Typography variant="headingSmall" component="h2" sx={{ margin: 0 }}>
          {t('pages.admin.breakGlass.own.title', 'Your elevation')}
        </Typography>
        {mine.isPending ? <LinearProgress /> : null}
        {mine.isError ? (
          <Alert severity="error" data-testid="admin-home-own-request-error">
            {elevationFailureReason(mine.error)}
          </Alert>
        ) : null}
        {mine.data === undefined ? null : <OwnStep mine={mine.data} />}
      </Stack>
    </AdminWritable>
  );
}

/** Home of a caller whose console is Break-glass alone: the request itself. */
export function HomeEmergencyRequest(): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.breakGlass}>
      <Stack spacing={2} data-testid="admin-home-emergency">
        <Typography variant="bodySmall" color="role.text">
          {t(
            'pages.admin.home.emergency',
            'Your role lets you ask for a break-glass elevation: a second person approves it, and someone else reviews it afterwards. If single sign-on is down and this form cannot complete, use the sealed sign-in of the runbook.',
          )}{' '}
          <Link href={docsLink(SEALED_SIGN_IN_DOC)} target="_blank" rel="noopener" data-testid="admin-home-runbook">
            {t('pages.admin.home.runbook', 'Sealed sign-in runbook')}
          </Link>
        </Typography>
        <BreakGlassOwnRequest />
      </Stack>
    </AdminWritable>
  );
}
