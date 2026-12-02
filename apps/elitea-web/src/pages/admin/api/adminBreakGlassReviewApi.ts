/**
 * REST client for the review after use of break-glass (ADR-0059 decision 5,
 * "Review after use"; R3.11, issue 2542) and the break-glass queues of Home
 * (R3.3b, issue 2612). The routes are in `v2.yaml` (`listElevations`,
 * `getElevationReview`, `reviewElevation`, `listElevationReverts`,
 * `markElevationRevertHandled`), so the calls come from orval.
 *
 * Who may review is the server's decision: the reviewers recorded when the
 * elevation ended. The console reads `can_review` from the review and the
 * caller's queue from `awaiting_review=true`; it never compares user ids.
 */
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import {
  getElevationReview,
  getGetElevationReviewQueryKey,
  getListElevationRevertsQueryKey,
  getListElevationsQueryKey,
  listElevationReverts,
  listElevations,
  markElevationRevertHandled,
  reviewElevation,
} from '@/shared/api/generated/admin/admin';
import type {
  ElevationList,
  ElevationReview,
  ElevationReviewInput,
  ElevationRevertHandled,
  ElevationRevertList,
} from '@/shared/api/generated/model';

import { bodyOf } from './adminBreakGlassApi';

/** Rows per page of the elevation list and of the revert list. */
export const BREAK_GLASS_PAGE_SIZE = 20;

/** Changes per page of a review: the route's largest page, so the flagged ones are on the first. */
export const REVIEW_CHANGES_PAGE_SIZE = 200;

/** The ledger, newest first: requests and elevations with their state. */
export function useElevationHistory(enabled: boolean, offset: number) {
  const params = { limit: BREAK_GLASS_PAGE_SIZE, offset };
  return useQuery({
    queryKey: getListElevationsQueryKey(params),
    queryFn: async (): Promise<ElevationList> => bodyOf(await listElevations(params), 200),
    enabled,
    retry: false,
    placeholderData: keepPreviousData,
  });
}

/** The elevations whose review waits for the caller, oldest end first. */
export function useElevationReviewQueue(enabled: boolean, offset = 0) {
  const params = { awaiting_review: true, limit: BREAK_GLASS_PAGE_SIZE, offset };
  return useQuery({
    queryKey: getListElevationsQueryKey(params),
    queryFn: async (): Promise<ElevationList> => bodyOf(await listElevations(params), 200),
    enabled,
    retry: false,
  });
}

/** One review: the elevation, its reviewers, its changes (one page), grants and reverts. */
export function useElevationReview(elevationId: string, offset: number) {
  const params = { limit: REVIEW_CHANGES_PAGE_SIZE, offset };
  return useQuery({
    queryKey: getGetElevationReviewQueryKey(elevationId, params),
    queryFn: async (): Promise<ElevationReview> => bodyOf(await getElevationReview(elevationId, params), 200),
    retry: false,
    placeholderData: keepPreviousData,
  });
}

/** The revert list: `open` reads only the entries nobody handled yet. */
export function useElevationReverts(enabled: boolean, open: boolean, offset = 0) {
  const params = { open, limit: BREAK_GLASS_PAGE_SIZE, offset };
  return useQuery({
    queryKey: getListElevationRevertsQueryKey(params),
    queryFn: async (): Promise<ElevationRevertList> => bodyOf(await listElevationReverts(params), 200),
    enabled,
    retry: false,
    placeholderData: keepPreviousData,
  });
}

/**
 * Records the attestation. The answer is the review as the route reads it,
 * so it replaces the page's copy; the lists and the queues read again.
 */
export function useRecordElevationReview(elevationId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (body: ElevationReviewInput): Promise<ElevationReview> =>
      bodyOf(await reviewElevation(elevationId, body), 200),
    onSettled: () =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: getGetElevationReviewQueryKey(elevationId) }),
        queryClient.invalidateQueries({ queryKey: getListElevationsQueryKey() }),
        queryClient.invalidateQueries({ queryKey: getListElevationRevertsQueryKey() }),
      ]),
  });
}

/** Marks one entry of the revert list handled; a second mark changes nothing. */
export function useMarkElevationRevertHandled() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (itemId: string): Promise<ElevationRevertHandled> =>
      bodyOf(await markElevationRevertHandled(itemId), 200),
    onSettled: () =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: getListElevationRevertsQueryKey() }),
        // A review shows its reverts: every open review reads them again.
        queryClient.invalidateQueries({
          predicate: (query) => typeof query.queryKey[0] === 'string' && query.queryKey[0].endsWith('/review'),
        }),
      ]),
  });
}
