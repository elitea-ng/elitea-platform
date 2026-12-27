/**
 * REST client for `Admin › Security › Break-glass` (ADR-0059 decision 5,
 * "Path 1"; R3.10a, issue 2541; R3.10b, issue 2617). The routes are in
 * `v2.yaml` (`createElevationRequest`, `getOwnElevationRequest`,
 * `listPendingElevationRequests`, `approveElevationRequest`,
 * `denyElevationRequest`, `startElevation`, `endElevation`), so the calls come
 * from orval; this module holds the envelope peel, the query keys and the
 * refusals' sentences.
 *
 * A start or an end changes what the session may do, so both refetch the
 * console capability document: the banner and the read-only wrapper follow
 * it, and no page is special-cased.
 */
import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';

import {
  approveElevationRequest,
  createElevationRequest,
  denyElevationRequest,
  endElevation,
  getGetAdminConsoleDocumentQueryKey,
  getGetOwnElevationRequestQueryKey,
  getListPendingElevationRequestsQueryKey,
  getOwnElevationRequest,
  listPendingElevationRequests,
  startElevation,
} from '@/shared/api/generated/admin/admin';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import type { Elevation, ElevationList, ElevationRequestCreate, OwnElevationRequest } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

const MINE_KEY = getGetOwnElevationRequestQueryKey();

/**
 * The body of the one success status. `eliteaFetch` rejects every non-2xx, so
 * this is the success; the check keeps the error bodies of the generated
 * union out of the type.
 */
export function bodyOf<R extends { readonly status: number; readonly data: unknown }, S extends R['status']>(
  response: R,
  status: S,
): Extract<R, { status: S }>['data'] {
  if (response.status !== status) throw new Error(`break-glass: unexpected status ${String(response.status)}`);
  return (response as Extract<R, { status: S }>).data;
}
const PENDING_KEY = getListPendingElevationRequestsQueryKey();
const CONSOLE_KEY = getGetAdminConsoleDocumentQueryKey();

/** The caller's latest request, the approving roles and the duration bounds. */
export function useOwnElevationRequest(enabled: boolean) {
  return useQuery({
    queryKey: MINE_KEY,
    queryFn: async (): Promise<OwnElevationRequest> => bodyOf(await getOwnElevationRequest(), 200),
    enabled,
    retry: false,
  });
}

/**
 * The requests that wait for the caller's answer, and the level an approval
 * gives. `poll: false` (Home's count) reads the queue when the page mounts
 * and polls no faster than the capability document.
 */
export function usePendingElevationRequests(enabled: boolean, poll = true) {
  return useQuery({
    queryKey: PENDING_KEY,
    queryFn: async (): Promise<ElevationList> => bodyOf(await listPendingElevationRequests(), 200),
    enabled,
    retry: false,
    // A request waits 30 minutes by default; a queue open on a phone should
    // see a new one without a reload.
    refetchInterval: poll ? 30_000 : false,
  });
}

function refreshLedger(queryClient: QueryClient): Promise<unknown> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: MINE_KEY }),
    queryClient.invalidateQueries({ queryKey: PENDING_KEY }),
  ]);
}

/**
 * Reads the capability document again, joining a read already in flight.
 */
export function refreshConsoleDocument(queryClient: QueryClient): Promise<unknown> {
  return queryClient.refetchQueries({ queryKey: CONSOLE_KEY, exact: true }, { cancelRefetch: false });
}

export function useCreateElevationRequest() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (body: ElevationRequestCreate): Promise<Elevation> => bodyOf(await createElevationRequest(body), 201),
    onSuccess: () => refreshLedger(queryClient),
  });
}

/** One answer to a waiting request: approve, or deny with a reason code. */
export type ElevationAnswer =
  | { readonly id: string; readonly approve: true }
  | { readonly id: string; readonly approve: false; readonly reasonCode: string };

export function useAnswerElevationRequest() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (answer: ElevationAnswer): Promise<Elevation> =>
      answer.approve
        ? bodyOf(await approveElevationRequest(answer.id), 200)
        : bodyOf(await denyElevationRequest(answer.id, { reason_code: answer.reasonCode }), 200),
    // A refusal can mean the request was answered meanwhile: read the queue again.
    onSettled: () => refreshLedger(queryClient),
  });
}

export function useStartElevation() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (id: string): Promise<Elevation> => bodyOf(await startElevation(id), 200),
    onSuccess: () => Promise.all([refreshLedger(queryClient), refreshConsoleDocument(queryClient)]),
  });
}

const SEALED_ENDED_KEY = ['admin', 'break-glass', 'sealed-session-ended'] as const;

export function useEndElevation() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (id: string): Promise<Elevation> => bodyOf(await endElevation(id), 200),
    // The end of a break-glass session signs it out with the elevation (the
    // answer clears its cookie): the console closes, and no document is read
    // again, since every read would be refused now.
    onSuccess: (ended) => {
      if (ended.path === 'sealed') queryClient.setQueryData(SEALED_ENDED_KEY, true);
    },
    // A refusal (`elevation_not_active`) means it ended already: the document
    // says so either way.
    onSettled: (ended) =>
      ended?.path === 'sealed'
        ? Promise.resolve()
        : Promise.all([refreshLedger(queryClient), refreshConsoleDocument(queryClient)]),
  });
}

/**
 * Whether this console ended its break-glass (sealed) session with End now.
 * The flag lives in the query cache, so it is gone with the page and never
 * outlives the console that set it.
 */
export function useSealedSessionEnded(): boolean {
  return useQuery({ queryKey: SEALED_ENDED_KEY, queryFn: () => false, enabled: false, initialData: false }).data;
}

/* ── refusals ──────────────────────────────────────────────────────────── */

/** The refusal's `code` (v2.yaml ElevationRefusal), or `undefined` for any other failure. */
export function elevationRefusalCode(error: unknown): string | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return undefined;
  const body = error.failure.body;
  if (typeof body !== 'object' || body === null) return undefined;
  const code = (body as { code?: unknown }).code;
  return typeof code === 'string' && code !== '' ? code : undefined;
}

const REFUSALS: Readonly<Record<string, () => string>> = {
  elevation_credential_refused: () =>
    t(
      'pages.admin.breakGlass.refusal.credential',
      'Break-glass works from a browser sign-in only. A token, an app session and a break-glass session cannot use it.',
    ),
  elevation_requester_not_eligible: () =>
    t(
      'pages.admin.breakGlass.refusal.requester',
      'The person who asks must hold the request role through their own roles, with an active account and session.',
    ),
  elevation_restricted: () =>
    t(
      'pages.admin.breakGlass.refusal.restricted',
      'This is not possible under an elevation. More time is a new request after this elevation ends.',
    ),
  elevation_request_pending: () =>
    t('pages.admin.breakGlass.refusal.pending', 'A request of yours is already waiting for an answer or for its start.'),
  elevation_duration_over_cap: () =>
    t('pages.admin.breakGlass.refusal.overCap', 'The duration is longer than this deployment allows.'),
  elevation_own_request: () =>
    t('pages.admin.breakGlass.refusal.own', 'You cannot answer your own request. A second person must approve it.'),
  elevation_approver_elevated: () =>
    t('pages.admin.breakGlass.refusal.approverElevated', 'You cannot answer a request while you hold an elevation.'),
  elevation_approver_not_eligible: () =>
    t('pages.admin.breakGlass.refusal.approver', 'Your own roles no longer let you approve this request.'),
  elevation_request_decided: () =>
    t('pages.admin.breakGlass.refusal.decided', 'Somebody answered this request already.'),
  elevation_request_expired: () =>
    t('pages.admin.breakGlass.refusal.expired', 'The request expired before an answer. The person must ask again.'),
  elevation_not_found: () => t('pages.admin.breakGlass.refusal.notFound', 'This request does not exist.'),
  elevation_other_session: () =>
    t(
      'pages.admin.breakGlass.refusal.otherSession',
      'Start the elevation in the browser session that made the request. An elevation applies to that one session only.',
    ),
  elevation_not_approved: () => t('pages.admin.breakGlass.refusal.notApproved', 'The request is not approved.'),
  elevation_already_started: () =>
    t('pages.admin.breakGlass.refusal.started', 'The elevation started already. More time is a new request.'),
  elevation_session_elevated: () =>
    t('pages.admin.breakGlass.refusal.sessionElevated', 'This session holds an active elevation already.'),
  elevation_approval_expired: () =>
    t('pages.admin.breakGlass.refusal.approvalExpired', 'The approval expired before the start. Make a new request.'),
  elevation_end_forbidden: () =>
    t('pages.admin.breakGlass.refusal.endForbidden', 'Only the holder or an approver can end this elevation.'),
  elevation_not_active: () => t('pages.admin.breakGlass.refusal.notActive', 'The elevation is not active.'),
  // The review after use (R2.9a; R3.11, issue 2542).
  elevation_reviewer_involved: () =>
    t(
      'pages.admin.breakGlass.refusal.reviewerInvolved',
      'You held, asked for or approved this elevation, so someone else reviews it.',
    ),
  elevation_reviewer_not_eligible: () =>
    t(
      'pages.admin.breakGlass.refusal.reviewerNotEligible',
      'Only the reviewers recorded when the elevation ended can record its review.',
    ),
  elevation_not_reviewable: () =>
    t(
      'pages.admin.breakGlass.refusal.notReviewable',
      'This elevation does not wait for a review: it has not ended, or someone reviewed it already.',
    ),
  revert_not_found: () => t('pages.admin.breakGlass.refusal.revertNotFound', 'This entry of the revert list does not exist.'),
};

/** A sentence for the failure: the refusal's own, the server's `error`, or a generic one. */
export function elevationFailureReason(error: unknown): string {
  const code = elevationRefusalCode(error);
  const known = code === undefined ? undefined : REFUSALS[code];
  if (known !== undefined) return known();
  if (error instanceof EliteaApiError && error.failure.kind === 'http') {
    const body = error.failure.body;
    const message = typeof body === 'object' && body !== null ? (body as { error?: unknown }).error : undefined;
    if (typeof message === 'string' && message !== '') return message;
  }
  if (error instanceof EliteaApiError && error.failure.kind === 'auth') {
    // 401: the session is gone or idle. The admin console has no sign-in
    // popup, so the sentence is the person's only sign of it.
    return t(
      'pages.admin.breakGlass.refusal.signedOut',
      'Your sign-in has ended, so this was not done. Sign in again to continue.',
    );
  }
  return t('pages.admin.breakGlass.refusal.generic', 'The request failed. Try again.');
}
