/**
 * The start of an approved elevation (ADR-0059 decision 5, "Path 1" step 4;
 * R3.10a, issue 2541), in the browser session that asked.
 *
 * The start needs a sign-in within the `break_glass` section's
 * re-authentication window. An older one answers `401
 * reauthentication_required` (R1.10), and the page sends the person to the
 * sign-in that renews this session (`shared/api/auth/reauthentication.ts`),
 * returning here. Back on the page the start runs once by itself; a second
 * refusal is shown, never followed by another automatic sign-in.
 *
 * SAML cannot renew the session yet (issue 3178): the identity provider
 * returns the sign-in with a cross-site POST that carries no session cookie,
 * so the new sign-in is a new session, and its start is refused with
 * `elevation_other_session`. The page says so and what to do instead, rather
 * than send the person through a sign-in that cannot help.
 */
import { useEffect, useRef, useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Link from '@mui/material/Link';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import {
  reauthenticationUrl,
  recentSignInRequest,
  saveReauthenticationDraft,
  takeReauthenticationDraft,
} from '@/shared/api/auth/reauthentication';
import type { Elevation } from '@/shared/api/generated/model';
import { docsLink } from '@/shared/brand';
import { t } from '@/shared/i18n';

import { useAdminWritable, useAdminWriteControl } from './adminWriteAccess';
import { ADMIN_ITEM } from './adminItemIds';
import { elevationFailureReason, useStartElevation } from './api/adminBreakGlassApi';
import { elevationLevelLabel, formatTimeLeft } from './breakGlassCopy';

/** The draft key that marks a start to run once the sign-in returns. */
const START_DRAFT = 'admin.break-glass.start';

/** Where the browser goes; a test replaces it. */
export interface StartNavigator {
  readonly assign: (url: string) => void;
  readonly currentPath: () => string;
}

const browserNavigator: StartNavigator = {
  assign: (url) => window.location.assign(url),
  currentPath: () => window.location.pathname + window.location.search,
};

type SignInProblem = 'saml' | 'unavailable' | 'again';

export interface BreakGlassStartStepProps {
  readonly request: Elevation;
  readonly navigator?: StartNavigator;
}

function SignInProblemNotice({ problem }: { readonly problem: SignInProblem }): ReactNode {
  if (problem === 'saml') {
    return (
      <Alert severity="warning" data-testid="break-glass-start-saml">
        {t(
          'pages.admin.breakGlass.start.saml',
          'Your sign-in is too old to start the elevation, and a SAML sign-in cannot renew this session yet. Sign out, sign in again, make a new request in the new session and have it approved, then start it within the time limit of that sign-in. If that is not possible, use the sealed sign-in of the break-glass runbook.',
        )}{' '}
        <Link href={docsLink('deployment/break-glass-runbook')} target="_blank" rel="noopener">
          {t('pages.admin.breakGlass.start.runbook', 'Break-glass runbook')}
        </Link>
      </Alert>
    );
  }
  if (problem === 'unavailable') {
    return (
      <Alert severity="warning" data-testid="break-glass-start-unavailable">
        {t(
          'pages.admin.breakGlass.start.unavailable',
          'The elevation needs a recent sign-in, and this session has no browser sign-in that can renew it.',
        )}
      </Alert>
    );
  }
  return (
    <Alert severity="warning" data-testid="break-glass-start-again">
      {t(
        'pages.admin.breakGlass.start.again',
        'The sign-in did not renew this session. Select Start elevation to sign in again.',
      )}
    </Alert>
  );
}

export function BreakGlassStartStep({ request, navigator = browserNavigator }: BreakGlassStartStepProps): ReactNode {
  const access = useAdminWritable(ADMIN_ITEM.breakGlass);
  const control = useAdminWriteControl();
  const start = access.guard(useStartElevation());
  const [problem, setProblem] = useState<SignInProblem | undefined>(undefined);
  const resumed = useRef(false);

  const run = (automatic: boolean): void => {
    setProblem(undefined);
    start.mutate(request.id, {
      onError: (error) => {
        const asked = recentSignInRequest(error);
        if (asked === null) return;
        if (asked.method === 'saml') return setProblem('saml');
        const url = reauthenticationUrl(asked, navigator.currentPath());
        if (url === null) return setProblem('unavailable');
        // Back from a sign-in that did not renew the session: say so, and
        // leave the next sign-in to the person.
        if (automatic) return setProblem('again');
        saveReauthenticationDraft(START_DRAFT, request.id);
        navigator.assign(url);
      },
    });
  };

  // Back from the sign-in: the start the person asked for runs once.
  useEffect(() => {
    if (resumed.current) return;
    resumed.current = true;
    if (takeReauthenticationDraft(START_DRAFT) === request.id) run(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once per mount, for the request on screen
  }, []);

  const refusal = start.isError && recentSignInRequest(start.error) === null ? elevationFailureReason(start.error) : undefined;
  return (
    <Stack spacing={1.5} data-testid="break-glass-start-step">
      <Typography variant="bodyMedium">
        {t(
          'pages.admin.breakGlass.start.approved',
          '{{approver}} approved your request at the {{level}} level. Start it within {{left}}, in this browser. It lasts {{minutes}} minutes from the start.',
          {
            approver: request.approver?.name ?? t('pages.admin.breakGlass.start.thePlatform', 'The platform'),
            level: elevationLevelLabel(request.level ?? ''),
            left: formatTimeLeft(request.time_left_seconds),
            minutes: request.duration_minutes ?? 0,
          },
        )}
      </Typography>
      <Typography variant="bodySmall" color="role.text">
        {t(
          'pages.admin.breakGlass.start.fresh',
          'The start needs a recent sign-in. If yours is too old, you sign in again and come back here.',
        )}
      </Typography>
      {problem === undefined ? null : <SignInProblemNotice problem={problem} />}
      {refusal === undefined ? null : (
        <Alert severity="error" data-testid="break-glass-start-error">
          {refusal}
        </Alert>
      )}
      <Box>
        <Button
          variant="elitea"
          color="alarm"
          disabled={control.disabled || start.isPending || start.isSuccess}
          data-testid="break-glass-start"
          onClick={() => run(false)}>
          {t('pages.admin.breakGlass.start.button', 'Start elevation')}
        </Button>
      </Box>
    </Stack>
  );
}
