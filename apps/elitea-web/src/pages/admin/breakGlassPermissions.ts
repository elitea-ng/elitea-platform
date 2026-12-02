/**
 * Which break-glass halves a page shows (ADR-0059 decision 5; R3.10a, R3.11,
 * R3.3b). Presentation only, from the actions of the capability document
 * (`./api/adminConsoleApi`, R4.9): the server answers every call for itself.
 */
import { useAdminConsole, type AdminConsoleAction } from './api/adminConsoleApi';

/** The break-glass actions, by the document's ids (`internal/adminaccess/console_actions.go`). */
export const BREAK_GLASS_ACTION = {
  request: 'break_glass_request',
  approve: 'break_glass_approve',
  review: 'break_glass_review',
  manage: 'break_glass_manage',
} as const satisfies Record<string, AdminConsoleAction>;

/**
 * The elevation list (`GET /admin/access/elevations`, the history and the
 * review queue) is an Access read, not a break-glass permission.
 */
const ELEVATION_LIST_ACTION: AdminConsoleAction = 'access_read';

/** The document's answer for an action: `undefined` while the document is unknown. */
export type HoldsAction = (action: AdminConsoleAction) => boolean | undefined;

export interface ConsoleActionAccess {
  /**
   * A page half: shown when the document grants the action, or could not be
   * read (the server then refuses what the caller may not do). While the
   * first read is pending it waits, so no half reads before the answer.
   */
  readonly mayUse: (action: AdminConsoleAction) => boolean;
  /**
   * A queue or a prompt that waits for the caller (Home): shown only when the
   * document is known and grants the action, so an unknown document never
   * shows a queue the caller may not act on.
   */
  readonly holds: (action: AdminConsoleAction) => boolean;
  /** The caller may read the elevation list, or the document is not known yet. */
  readonly elevationListMayUse: boolean;
  /** The caller may read the elevation list, by a known document. */
  readonly elevationListHolds: boolean;
  /** The first read of the document has not answered: a page waits rather than concluding. */
  readonly pending: boolean;
}

/** The two readings of one document answer; `pending` while the first read has not answered. */
function consoleActionAccess(holdsAction: HoldsAction, pending = false): ConsoleActionAccess {
  const mayUse = (action: AdminConsoleAction): boolean => !pending && holdsAction(action) !== false;
  const holds = (action: AdminConsoleAction): boolean => holdsAction(action) === true;
  return {
    mayUse,
    holds,
    elevationListMayUse: mayUse(ELEVATION_LIST_ACTION),
    elevationListHolds: holds(ELEVATION_LIST_ACTION),
    pending,
  };
}

/** The break-glass halves for the caller, from the capability document. */
export function useConsoleActionAccess(): ConsoleActionAccess {
  const { holdsAction, status } = useAdminConsole();
  return consoleActionAccess(holdsAction, status === 'pending');
}
