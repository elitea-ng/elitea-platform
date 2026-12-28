/**
 * The break-glass banner (ADR-0059 decision 5, "Loud"; decision 6, the
 * failure states; R3.10b, issue 2617): on every page of an elevated session,
 * the level, the time left and "End now".
 *
 * The countdown runs from the expiry of the capability document against the
 * server's time in the same document (`server_time`), never the browser's
 * clock alone: a browser clock that is minutes off would otherwise show an
 * elevation as running after the server stopped granting it.
 *
 * Three states, on `data-state`:
 *
 *  - `active`: the level and the time left;
 *  - `expiring`: under five minutes left, the banner changes colour and says so;
 *  - `ended`: at the expiry. The banner says the elevation ended and reads
 *    the capability document again. The read-only wrapper follows the new
 *    document, so every page turns read-only (or its item closes) without a
 *    reload and without a page of its own knowing about elevations.
 *
 * "End now" ends the elevation (`POST .../end`) and reads the document
 * again; the banner is then gone, with no ended notice. A failed end says why
 * under the text of the banner, on its own line (a failure beside the button
 * had no room, and the document read that follows rebuilt the banner and took
 * the message with it: the mutation lives above the countdown now). In a
 * break-glass (sealed) session the end signs the person out: the console
 * shows `SealedSessionEnded` in place of its pages (`AdminLayout`).
 */
import { useCallback, useEffect, useState, type ReactNode } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';

import type { AdminConsoleElevation } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { useAdminWritable } from './adminWriteAccess';
import { ADMIN_ITEM } from './adminItemIds';
import { elevationFailureReason, refreshConsoleDocument, useEndElevation } from './api/adminBreakGlassApi';
import { useAdminConsole } from './api/adminConsoleApi';
import { elevationLevelLabel, formatTimeLeft } from './breakGlassCopy';

/** Under this many seconds the banner warns that the elevation ends soon (decision 6). */
const EXPIRING_SECONDS = 5 * 60;

const TICK_MS = 1000;

/** The seconds left at the browser time `clientNow`, on the server's clock. */
function secondsLeft(elevation: AdminConsoleElevation, anchor: ClockAnchor, clientNow: number): number {
  const serverNow = anchor.server + (clientNow - anchor.client);
  return Math.ceil((Date.parse(elevation.expires_at) - serverNow) / 1000);
}

/** The server's time and the browser's time at the moment the document was first shown. */
interface ClockAnchor {
  readonly server: number;
  readonly client: number;
}

function anchorOf(elevation: AdminConsoleElevation): ClockAnchor {
  const client = Date.now();
  const server = Date.parse(elevation.server_time);
  // A document without a readable server time counts on the browser's clock.
  return { server: Number.isNaN(server) ? client : server, client };
}

type EndMutation = ReturnType<typeof useEndElevation>;

interface CountdownProps {
  readonly elevation: AdminConsoleElevation;
  readonly onExpired: (id: string) => void;
  /** The end of the elevation, owned above the countdown so a failure outlives its rebuild. */
  readonly end: EndMutation;
}

function EndNow({ elevationId, end }: { readonly elevationId: string; readonly end: EndMutation }) {
  return (
    <Button
      color="inherit"
      size="small"
      variant="outlined"
      disabled={end.isPending}
      data-testid="break-glass-banner-end"
      onClick={() => end.mutate(elevationId)}
    >
      {t('pages.admin.breakGlass.banner.endNow', 'End now')}
    </Button>
  );
}

/** Why End now failed, on a line of its own under the text of the banner. */
function EndFailure({ end, elevationId }: { readonly end: EndMutation; readonly elevationId: string }): ReactNode {
  // Only the failure of THIS elevation's end: a later elevation starts clean.
  if (!end.isError || end.variables !== elevationId) return null;
  return (
    <Box
      component="span"
      role="alert"
      data-testid="break-glass-banner-end-error"
      sx={{ display: 'block', fontWeight: 600 }}
    >
      {elevationFailureReason(end.error)}
    </Box>
  );
}

function ElevationCountdown({ elevation, onExpired, end }: CountdownProps): ReactNode {
  const [anchor] = useState(() => anchorOf(elevation));
  const [clientNow, setClientNow] = useState(anchor.client);
  useEffect(() => {
    const timer = setInterval(() => setClientNow(Date.now()), TICK_MS);
    return () => clearInterval(timer);
  }, []);
  const left = secondsLeft(elevation, anchor, clientNow);
  const expired = left <= 0;
  useEffect(() => {
    if (expired) onExpired(elevation.id);
  }, [expired, elevation.id, onExpired]);
  if (expired) return <EndedNotice />;
  const expiring = left < EXPIRING_SECONDS;
  const level = elevationLevelLabel(elevation.level);
  return (
    <Alert
      severity={expiring ? 'error' : 'warning'}
      variant="filled"
      data-testid="break-glass-banner"
      data-state={expiring ? 'expiring' : 'active'}
      action={<EndNow elevationId={elevation.id} end={end} />}
    >
      <span data-testid="break-glass-banner-text">
        {expiring
          ? t(
              'pages.admin.breakGlass.banner.expiring',
              'Break-glass elevation at the {{level}} level ends in {{left}}. Save your work: the pages turn read-only when it ends.',
              { level, left: formatTimeLeft(left) },
            )
          : t('pages.admin.breakGlass.banner.active', 'Break-glass elevation at the {{level}} level: {{left}} left.', {
              level,
              left: formatTimeLeft(left),
            })}
      </span>
      <EndFailure end={end} elevationId={elevation.id} />
    </Alert>
  );
}

function EndedNotice({ onDismiss }: { readonly onDismiss?: () => void }): ReactNode {
  return (
    <Alert
      severity="info"
      variant="filled"
      data-testid="break-glass-banner"
      data-state="ended"
      {...(onDismiss === undefined ? {} : { onClose: onDismiss })}
    >
      {t(
        'pages.admin.breakGlass.banner.ended',
        'The break-glass elevation ended. The pages show what your own roles allow.',
      )}
    </Alert>
  );
}

export function BreakGlassBanner(): ReactNode {
  const { elevation } = useAdminConsole();
  const queryClient = useQueryClient();
  const access = useAdminWritable(ADMIN_ITEM.breakGlass);
  const end = access.guard(useEndElevation());
  // The elevation that ran out while this console was open: its ended notice
  // stays until the person dismisses it or another elevation starts. An
  // elevation ended with End now leaves none: it never ran out.
  const [ranOut, setRanOut] = useState<string | null>(null);
  const onExpired = useCallback(
    (id: string) => {
      setRanOut(id);
      void refreshConsoleDocument(queryClient);
    },
    [queryClient],
  );
  if (elevation !== null && elevation !== undefined) {
    // A new elevation replaces the ended notice of an earlier one, so its
    // End now leaves no notice behind (derived state, set while rendering).
    if (ranOut !== null && ranOut !== elevation.id) setRanOut(null);
    return (
      <ElevationCountdown
        key={`${elevation.id}:${elevation.server_time}`}
        elevation={elevation}
        onExpired={onExpired}
        end={end}
      />
    );
  }
  return ranOut === null ? null : <EndedNotice onDismiss={() => setRanOut(null)} />;
}
