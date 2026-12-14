/**
 * The Audit Trail type filter's vocabulary (ADR-0058 E10.8, issue 3646).
 *
 * It used to be a JSON copy of the server's `audit.EventTypes` that a Go test
 * compared with the server. It is now the server's own answer, through the
 * generated `listAuditEventTypes` hook, so there is one list.
 */
import type { UseQueryResult } from '@tanstack/react-query';

import { useListAuditEventTypes } from '@/shared/api/generated/admin/admin';
import type { AuditEventTypeEntry, AuditEventTypeList } from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';

/** The vocabulary does not change while a release runs: read it once a session. */
const AUDIT_EVENT_TYPES_STALE_MS = 60 * 60 * 1000;

/**
 * `listAuditEventTypes` (ADR-0058 E10.8): the event-type vocabulary of
 * `centry.audit_events`, each type with the tab that shows it, then the
 * legacy types the user tab keeps showing (`legacy: true`). The server's
 * `audit.EventTypes` is the one list; the trail's reads refuse any other
 * `event_type`, so the type filter offers exactly these.
 */
export function useAuditEventTypes(): UseQueryResult<readonly AuditEventTypeEntry[], unknown> {
  return useListAuditEventTypes({
    query: {
      staleTime: AUDIT_EVENT_TYPES_STALE_MS,
      select: (response) => (unwrapBody(response) as Partial<AuditEventTypeList> | undefined)?.event_types ?? [],
    },
  });
}

/** The types the type dropdown offers on `tab`, in the server's order. */
export function eventTypesOfTab(
  entries: readonly AuditEventTypeEntry[],
  tab: 'user' | 'system',
): readonly AuditEventTypeEntry[] {
  return entries.filter((entry) => entry.tab === tab);
}

