/**
 * The caller's own side of break-glass (ADR-0059 decision 5, "Path 1"; R3.10a,
 * issue 2541): the request form, the request that waits for an answer, the
 * start step of an approved one, and the elevation that runs.
 *
 * It reads the caller's latest request (`GET /console/access/elevations/mine`)
 * and shows the step that request is at. A denied or expired request shows
 * its outcome above a new form. Home (R3.3b, `./HomeBreakGlass`) shows the
 * same steps, with a link to this page in place of the form.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import LinearProgress from '@mui/material/LinearProgress';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { Elevation, OwnElevationRequest } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { adminRoleLabel } from './adminRoleCopy';
import { BreakGlassRequestForm } from './BreakGlassRequestForm';
import { BreakGlassStartStep } from './BreakGlassStartStep';
import { elevationFailureReason, useOwnElevationRequest } from './api/adminBreakGlassApi';
import { elevationDenialLabel, elevationLevelLabel, formatTimeLeft } from './breakGlassCopy';

export function BreakGlassOwnWaiting({
  request,
  roles,
}: {
  readonly request: Elevation;
  readonly roles: readonly string[];
}) {
  return (
    <Alert severity="info" data-testid="break-glass-own-waiting">
      {t(
        'pages.admin.breakGlass.own.waiting',
        'Your request waits for a second person to approve it: {{left}} left. These roles can approve it: {{roles}}.',
        {
          left: formatTimeLeft(request.time_left_seconds),
          roles: roles.map((name) => adminRoleLabel(name)).join(', '),
        },
      )}
    </Alert>
  );
}

export function BreakGlassOwnActive({ request }: { readonly request: Elevation }) {
  return (
    <Alert severity="warning" data-testid="break-glass-own-active">
      {t(
        'pages.admin.breakGlass.own.active',
        'Your elevation at the {{level}} level is active for {{left}}, in the browser session that started it. End it from the banner when you are done.',
        { level: elevationLevelLabel(request.level ?? ''), left: formatTimeLeft(request.time_left_seconds) },
      )}
    </Alert>
  );
}

/** The outcome of the latest request, above a new form; `null` when there is nothing to say. */
export function BreakGlassOwnOutcome({ request }: { readonly request: Elevation | null }) {
  if (request?.state === 'denied') {
    return (
      <Alert severity="warning" data-testid="break-glass-own-denied">
        {t('pages.admin.breakGlass.own.denied', 'Your last request was denied: {{reason}}. You can make a new one.', {
          reason: elevationDenialLabel(request.denial_reason_code ?? ''),
        })}
      </Alert>
    );
  }
  if (request?.state === 'request_expired') {
    return (
      <Alert severity="warning" data-testid="break-glass-own-expired">
        {t(
          'pages.admin.breakGlass.own.expired',
          'Your last request expired: nobody answered it in time, or it was not started in time. You can make a new one.',
        )}
      </Alert>
    );
  }
  return null;
}

function Step({ mine }: { readonly mine: OwnElevationRequest }): ReactNode {
  const { request } = mine;
  switch (request?.state) {
    case 'requested':
      return <BreakGlassOwnWaiting request={request} roles={mine.approving_roles} />;
    case 'approved':
      return <BreakGlassStartStep request={request} />;
    case 'active':
      return <BreakGlassOwnActive request={request} />;
    case undefined:
    default:
      return (
        <Stack spacing={2}>
          <BreakGlassOwnOutcome request={request ?? null} />
          <BreakGlassRequestForm
            defaultMinutes={mine.default_duration_minutes}
            maxMinutes={mine.max_duration_minutes}
          />
        </Stack>
      );
  }
}

export function BreakGlassOwnRequest(): ReactNode {
  const mine = useOwnElevationRequest(true);
  return (
    <Stack spacing={2} component="section" data-testid="break-glass-own">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.breakGlass.own.title', 'Your elevation')}
      </Typography>
      {mine.isPending ? <LinearProgress /> : null}
      {mine.isError ? (
        <Alert severity="error" data-testid="break-glass-own-error">
          {elevationFailureReason(mine.error)}
        </Alert>
      ) : null}
      {mine.data === undefined ? null : <Step mine={mine.data} />}
    </Stack>
  );
}
