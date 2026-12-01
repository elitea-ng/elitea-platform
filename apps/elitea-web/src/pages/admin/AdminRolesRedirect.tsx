/**
 * `/roles`, the old address of the permission matrix: it opens the Matrix
 * tab of Access (ADR-0059 R3.9b, issue 2615), replacing the history entry so
 * Back does not bounce through the redirect.
 */
import type { ReactNode } from 'react';

import { Navigate } from '@tanstack/react-router';

import { MATRIX_TAB, accessTabLocation } from './accessTabs';

export function AdminRolesRedirect(): ReactNode {
  return <Navigate {...accessTabLocation(MATRIX_TAB, true)} />;
}
