/**
 * REST client for `Console › Connector requests` (ADR-0044 decision 1, #1501):
 * the approval queue of every project's connector requests. The operations
 * come from orval (`listAdminConnectorRequests`, `approveConnectorRequest`,
 * `rejectConnectorRequest`); this module holds the envelope peel, the query
 * keys and the refusal sentence.
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import {
  approveConnectorRequest,
  createConnectorInventoryRequests,
  getConnectorInventory,
  listAdminConnectorRequests,
  rejectConnectorRequest,
} from '@/shared/api/generated/admin/admin';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import type {
  ConnectorApprovalOutcome,
  ConnectorInventory,
  ConnectorInventoryOutcome,
  ConnectorRequest,
  ConnectorRequestState,
} from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';

import { keepWhilePaging } from './keepWhilePaging';

const KEY = ['admin', 'connector-requests'] as const;
const INVENTORY_KEY = ['admin', 'connector-inventory'] as const;

function requestRows(response: unknown): ConnectorRequest[] {
  const body = unwrapBody(response);
  if (typeof body === 'object' && body !== null) {
    const rows = (body as { rows?: unknown }).rows;
    if (Array.isArray(rows)) return rows as ConnectorRequest[];
  }
  throw new Error('connector requests: the server answered with an unrecognised body');
}

/** One page of the queue; `total` counts every request of the state. */
interface ConnectorRequestPage {
  readonly rows: readonly ConnectorRequest[];
  readonly total: number;
}

function requestTotal(response: unknown): number {
  const body = unwrapBody(response);
  if (typeof body === 'object' && body !== null) {
    const total = (body as { total?: unknown }).total;
    if (typeof total === 'number') return total;
  }
  throw new Error('connector requests: the server answered with an unrecognised body');
}

/** How many requests of one state the queue holds: the list's own total (Console › Home, issue 2533). */
export function useAdminConnectorRequestCount(state: ConnectorRequestState) {
  return useQuery({
    queryKey: [...KEY, state, 'total'],
    queryFn: async () => requestTotal(await listAdminConnectorRequests({ state })),
  });
}

/** One page of the queue, of one state or every state (`''`). */
export function useAdminConnectorRequests(
  state: ConnectorRequestState | '',
  page: { readonly limit: number; readonly offset: number },
) {
  const queryKey = [...KEY, state, page];
  return useQuery({
    queryKey,
    queryFn: async (): Promise<ConnectorRequestPage> => {
      const response = await listAdminConnectorRequests({ ...(state === '' ? {} : { state }), ...page });
      return { rows: requestRows(response), total: requestTotal(response) };
    },
    placeholderData: keepWhilePaging(queryKey),
  });
}

export interface ConnectorDecision {
  readonly id: string;
  readonly approve: boolean;
  readonly reason: string;
}

export function useDecideConnectorRequest() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({ id, approve, reason }: ConnectorDecision): Promise<ConnectorRequest> => {
      if (approve) {
        const outcome = unwrapBody(await approveConnectorRequest(id, reason === '' ? {} : { reason })) as ConnectorApprovalOutcome;
        return outcome.request;
      }
      return unwrapBody(await rejectConnectorRequest(id, { reason })) as ConnectorRequest;
    },
    onSuccess: () => queryClient.invalidateQueries({ queryKey: KEY }),
  });
}

/**
 * The connectors in use that no approved request covers: what switching the
 * catalogue mode to approved_only would refuse. `enabled` lets a caller that
 * only needs it in one state (the Configuration page, while approved_only is
 * being chosen) skip the scan otherwise.
 */
export function useConnectorInventory(enabled = true) {
  return useQuery({
    queryKey: INVENTORY_KEY,
    enabled,
    retry: false,
    queryFn: async () => unwrapBody(await getConnectorInventory()) as ConnectorInventory,
  });
}

/** Creates a submitted request for every connector in use without an open or approved one. */
export function useCreateInventoryRequests() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (): Promise<ConnectorInventoryOutcome> =>
      unwrapBody(await createConnectorInventoryRequests()) as ConnectorInventoryOutcome,
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: KEY });
      await queryClient.invalidateQueries({ queryKey: INVENTORY_KEY });
    },
  });
}

/** The server's sentence for a refused decision (self-approval, a missing attestation, a disabled type…). */
export function describeDecisionError(error: unknown): string {
  if (error instanceof EliteaApiError && error.failure.kind === 'http') {
    const body = error.failure.body;
    const message = typeof body === 'object' && body !== null ? (body as Record<string, unknown>)['message'] : undefined;
    if (typeof message === 'string' && message !== '') return message;
  }
  return t('pages.admin.connectorRequests.decisionError', 'The decision could not be recorded. Try again.');
}
