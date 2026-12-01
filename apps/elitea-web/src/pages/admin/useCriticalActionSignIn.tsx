/**
 * The console's half of recent authentication for critical actions
 * (ADR-0059 R4.1, issue 2547), mounted once by `AdminLayout`.
 *
 * - A write of any page that the server refuses with 401
 *   `reauthentication_required` on a critical route sends the person through
 *   the sign-in the server named, keeping the write
 *   (`signInAgainForCriticalAction`).
 * - Back on the page, the kept write is offered once
 *   (`CriticalActionReplayDialog`).
 *
 * Watching the mutation cache keeps this in one place: no page handles the
 * refusal itself, and a new critical control needs nothing here.
 */
import { useQueryClient } from '@tanstack/react-query';
import { useEffect, useState, type ReactNode } from 'react';

import { CriticalActionReplayDialog } from './CriticalActionReplayDialog';
import {
  signInAgainForCriticalAction,
  takeCriticalActionReplay,
  type CriticalActionReplay,
  type SignInNavigator,
} from './criticalActionSignIn';

const browserNavigator: SignInNavigator = {
  assign: (url) => window.location.assign(url),
  currentPath: () => window.location.pathname + window.location.search,
};

/** `navigator` is a seam for tests; the console passes none. */
export function useCriticalActionSignIn(navigator: SignInNavigator = browserNavigator): ReactNode {
  const queryClient = useQueryClient();
  const [replay, setReplay] = useState<CriticalActionReplay | null>(null);
  useEffect(() => {
    // In an effect, not a state initializer: the draft is read once, and a
    // second (strict-mode) read finds nothing and changes nothing.
    const taken = takeCriticalActionReplay(navigator.currentPath());
    if (taken !== null) setReplay(taken);
  }, [navigator]);
  useEffect(
    () =>
      queryClient.getMutationCache().subscribe((event) => {
        if (event.type !== 'updated' || event.action.type !== 'error') return;
        signInAgainForCriticalAction(event.action.error, navigator);
      }),
    [queryClient, navigator],
  );
  return replay === null ? null : (
    <CriticalActionReplayDialog
      replay={replay}
      onDone={() => setReplay(null)}
    />
  );
}
