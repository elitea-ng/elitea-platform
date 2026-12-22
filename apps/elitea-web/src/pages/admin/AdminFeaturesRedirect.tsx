/**
 * `/features`, the old address of the Features page: its sections are
 * sections of Configuration now (#4201), so the address opens Configuration,
 * replacing the history entry so Back does not bounce through the redirect.
 */
import type { ReactNode } from 'react';

import { Navigate } from '@tanstack/react-router';

/**
 * The admin router's own routes are not in the typed route union the main
 * app registers, so the target is cast: the same reach `accessTabLocation`
 * takes for `/roles`.
 */
const CONFIGURATION = '/configuration' as never;

export function AdminFeaturesRedirect(): ReactNode {
  return <Navigate to={CONFIGURATION} replace />;
}
