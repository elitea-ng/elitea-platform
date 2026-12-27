/**
 * Data layer of Console > Security signals > Overview (ADR-0058 decision 9,
 * E5.3, issue 2405). Every call goes through the GENERATED fetchers; this
 * module peels the transport envelope (`eliteaFetch` resolves the envelope,
 * not the body).
 *
 *   GET /console/security_signals/aggregates   the counts (E5.2b)
 *   GET /console/security_signals/posture      the posture entries (E5.18)
 *   GET /console/security_signals/client_health  the Client health card (E9.12)
 *
 * All three are gated on `security.signals.view`. The card's access entries are
 * `useAccessPosture` (`./adminAccessPostureApi`), read by
 * `useSecurityAccessPosture` below.
 */
import { useQuery, type UseQueryResult } from '@tanstack/react-query';

import {
  getClientHealth,
  getGetClientHealthQueryKey,
  getGetSecuritySignalAggregatesQueryKey,
  getGetSecuritySignalPostureQueryKey,
  getSecuritySignalAggregates,
  getSecuritySignalPosture,
} from '@/shared/api/generated/admin/admin';
import type { ClientHealth, SecuritySignalAggregates, SecuritySignalPostureEntry } from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';

import { useAccessPosture, type AccessPostureRead } from './adminAccessPostureApi';
import { useAdminConsole } from './adminConsoleApi';

export type { ClientHealth, SecuritySignalAggregates, SecuritySignalPostureEntry };

/** `GET /console/security_signals/aggregates` over the 24 hours before now, in 1 hour buckets. */
export function useSecuritySignalAggregates(): UseQueryResult<SecuritySignalAggregates, Error> {
  const params = { bucket: '1h' };
  return useQuery({
    queryKey: getGetSecuritySignalAggregatesQueryKey(params),
    queryFn: async ({ signal }): Promise<SecuritySignalAggregates> =>
      unwrapBody(await getSecuritySignalAggregates(params, { signal })) as SecuritySignalAggregates,
  });
}

/** `GET /console/security_signals/posture`: the entries, in the server's order. */
export function useSecuritySignalPosture(): UseQueryResult<readonly SecuritySignalPostureEntry[], Error> {
  return useQuery({
    queryKey: getGetSecuritySignalPostureQueryKey(),
    queryFn: async ({ signal }): Promise<readonly SecuritySignalPostureEntry[]> => {
      const body = unwrapBody(await getSecuritySignalPosture({ signal })) as
        | { entries?: SecuritySignalPostureEntry[] }
        | undefined;
      return body?.entries ?? [];
    },
  });
}

/**
 * The access posture for the card (ADR-0058 decision 9). It needs
 * `access.roles.view`, which a custom role with only the signal view lacks,
 * and a refusal would itself be an `access.authz_denied` signal about the
 * viewer. So it is asked only of a stated holder of the `access_read` action
 * (the console reads no permission list, R4.9): an unknown document asks
 * nothing. A 404, a server without the route, is `absent`.
 */
export function useSecurityAccessPosture(): AccessPostureRead {
  const { holdsAction } = useAdminConsole();
  return useAccessPosture({ enabled: holdsAction('access_read') === true, absentOn404: true });
}

/**
 * `GET /console/security_signals/client_health` (ADR-0058 E9.12): the
 * aggregates of the client error report window. Asked only of a caller the
 * console document opens the Security signals item for (the item carries
 * `security.signals.view`): an unknown document, or one without the item,
 * asks nothing, so the card never sends a request the server refuses.
 */
export interface ClientHealthRead {
  /** Whether the caller may read it; `undefined` while the console document is unknown. */
  readonly allowed: boolean | undefined;
  readonly query: UseQueryResult<ClientHealth, Error>;
}

export function useClientHealth(): ClientHealthRead {
  const { itemLevel } = useAdminConsole();
  const level = itemLevel('security-signals');
  const allowed = level === undefined ? undefined : level !== null;
  const query = useQuery({
    queryKey: getGetClientHealthQueryKey(),
    queryFn: async ({ signal }): Promise<ClientHealth> => unwrapBody(await getClientHealth({ signal })) as ClientHealth,
    enabled: allowed === true,
  });
  return { allowed, query };
}
