/**
 * Data layer of the notification routes on Console › Security signals › Rules
 * (ADR-0058 decision 9, E5.6d, issue 2673). Every call goes through the
 * GENERATED fetchers; this module peels the transport envelope.
 *
 *   GET    /console/security_signal_routes              security.signals.view
 *   POST   /console/security_signal_routes              security.signals.manage
 *   PUT    /console/security_signal_routes/{route_id}   security.signals.manage
 *   DELETE /console/security_signal_routes/{route_id}   security.signals.manage
 *
 * A body names recipients by role or by user id, never by an address. A
 * write reads the list again.
 */
import { useMutation, useQuery, useQueryClient, type UseMutationResult, type UseQueryResult } from '@tanstack/react-query';

import {
  createSecuritySignalRoute,
  deleteSecuritySignalRoute,
  getListSecuritySignalRoutesQueryKey,
  listSecuritySignalRoutes,
  updateSecuritySignalRoute,
} from '@/shared/api/generated/admin/admin';
import type { SecuritySignalRoute, SecuritySignalRouteWrite } from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';

export type { SecuritySignalRoute, SecuritySignalRouteWrite };

/** The routes and the floor types the default route must keep sending. */
interface RouteListing {
  readonly routes: readonly SecuritySignalRoute[];
  readonly floorTypes: readonly string[];
}

/** `GET /console/security_signal_routes`: the default route first. */
export function useSecuritySignalRoutes(): UseQueryResult<RouteListing, Error> {
  return useQuery({
    queryKey: getListSecuritySignalRoutesQueryKey(),
    queryFn: async ({ signal }): Promise<RouteListing> => {
      const body = unwrapBody(await listSecuritySignalRoutes({ signal })) as { routes?: unknown; floor_types?: unknown } | undefined;
      // A body without the list is a failed read, never "no routes".
      if (!Array.isArray(body?.routes)) throw new Error('admin/security_signal_routes: the answer holds no routes list');
      const floorTypes = Array.isArray(body.floor_types) ? (body.floor_types as string[]) : [];
      return { routes: body.routes as SecuritySignalRoute[], floorTypes };
    },
  });
}

function useRefreshRoutes(): () => Promise<void> {
  const queryClient = useQueryClient();
  return () => queryClient.invalidateQueries({ queryKey: getListSecuritySignalRoutesQueryKey() });
}

interface RouteSaveInput {
  /** The route to replace; absent creates one. */
  readonly id: string | undefined;
  readonly body: SecuritySignalRouteWrite;
}

/** `POST` (no id) or `PUT .../{route_id}`: the stored route. */
export function useSaveSecuritySignalRoute(): UseMutationResult<SecuritySignalRoute, Error, RouteSaveInput> {
  const refresh = useRefreshRoutes();
  return useMutation({
    mutationFn: async ({ id, body }: RouteSaveInput): Promise<SecuritySignalRoute> =>
      unwrapBody(id === undefined ? await createSecuritySignalRoute(body) : await updateSecuritySignalRoute(id, body)) as SecuritySignalRoute,
    onSuccess: refresh,
  });
}

/** `DELETE .../{route_id}`: never the default route (the server answers 409). */
export function useDeleteSecuritySignalRoute(): UseMutationResult<void, Error, string> {
  const refresh = useRefreshRoutes();
  return useMutation({
    mutationFn: async (id: string): Promise<void> => {
      await deleteSecuritySignalRoute(id);
    },
    onSuccess: refresh,
  });
}
