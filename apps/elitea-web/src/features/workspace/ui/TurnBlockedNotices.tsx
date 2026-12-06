/**
 * The blocked notices of a failed turn (ADR-0058 decision 10, E6.4 and E6.5): the one notice the web shows
 * (`BlockedNotice`), in place of the turn's generic error.
 *
 * A cloud thread's answer brings its notices in `error.notices` (the failure frame's, replaced by the notices route's
 * answer when the turn settles). A local turn's host passes the gateway's code, stage, reference and wait in its
 * `error` event and writes no sentence of its own: the notice is built here from the code (client-core's
 * `gatewayRefusalNotice`), unless the page already put the route's answer in `error.notices`. The control's name
 * comes only from that route, and only when the tenant allows it.
 */
import Box from '@mui/material/Box';

import { gatewayRefusalNotice, type BlockedNotice as Notice } from '@elitea/client-core/stream';

import { BlockedNotice } from '@/shared/ui/BlockedNotice';

import type { TurnErrorView } from '../model/failureEvents';

/** The notices a failed turn shows in place of its error: the page's, or the one its gateway refusal code means. */
export function turnBlockedNotices(error: TurnErrorView): readonly Notice[] {
  if (error.notices !== undefined && error.notices.length > 0) return error.notices;
  const local = gatewayRefusalNotice(error);
  return local === undefined ? [] : [local];
}

export function TurnBlockedNotices({ notices }: { notices: readonly Notice[] }): React.JSX.Element {
  return (
    <Box data-testid="turn-blocked-notices" sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
      {notices.map((notice, index) => (
        <BlockedNotice key={`${notice.kind}:${notice.stage ?? ''}:${notice.reference ?? String(index)}`} notice={notice} />
      ))}
    </Box>
  );
}
