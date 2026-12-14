/**
 * Data layer of the security signal responses (ADR-0058 decision 5, E5.14c,
 * issue 2677). Every call goes through the GENERATED fetchers; this module
 * peels the transport envelope.
 *
 *   GET  /admin/security_signal_responses                     security.signals.review
 *   POST /admin/security_signal_responses/{response_id}:end   security.signals.review
 *   POST /admin/security_signals/{signal_id}/actions/throttle_user
 *        security.signals.review and llm.policy.manage
 *
 * A response names its person by the subject surrogate only. A start or an
 * end reads the list, and the signal reads, again.
 */
import { useMutation, useQuery, useQueryClient, type UseMutationResult, type UseQueryResult } from '@tanstack/react-query';

import {
  actOnSecuritySignal,
  endSecuritySignalResponse,
  getListSecuritySignalResponsesQueryKey,
  listSecuritySignalResponses,
} from '@/shared/api/generated/admin/admin';
import type { SecuritySignalResponse, SecuritySignalReview } from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';

import type { ReviewReason } from './securitySignalTriageApi';

export type { SecuritySignalResponse };

/** Every response list and every signal read: a start or an end changes them. */
const READS = ['/admin/security_signal_responses', '/admin/security_signals', '/elitea_core/security_signals/'] as const;

function useRefresh(): () => void {
  const queryClient = useQueryClient();
  return () => {
    void queryClient.invalidateQueries({
      predicate: (query) => {
        const head = query.queryKey[0];
        return typeof head === 'string' && READS.some((prefix) => head.startsWith(prefix));
      },
    });
  };
}

/** `GET /admin/security_signal_responses`: active first, then those ended in the last 7 days. */
export function useSecuritySignalResponses(): UseQueryResult<readonly SecuritySignalResponse[], Error> {
  return useQuery({
    queryKey: getListSecuritySignalResponsesQueryKey(),
    queryFn: async ({ signal }): Promise<readonly SecuritySignalResponse[]> => {
      const body = unwrapBody(await listSecuritySignalResponses(undefined, { signal })) as { responses?: unknown } | undefined;
      // A body without the list is a failed read, never "no responses".
      if (!Array.isArray(body?.responses)) throw new Error('admin/security_signal_responses: the answer holds no responses list');
      return body.responses as SecuritySignalResponse[];
    },
  });
}

/** `POST .../{response_id}:end`: the response ends now. */
export function useEndSecuritySignalResponse(): UseMutationResult<void, Error, number> {
  const refresh = useRefresh();
  return useMutation({
    mutationFn: async (id: number): Promise<void> => {
      await endSecuritySignalResponse(id);
    },
    onSuccess: refresh,
  });
}

interface ThrottleInput {
  readonly reasonCode: ReviewReason;
  readonly durationSeconds: number;
  readonly requestsPerMin: number;
}

/** `POST .../actions/throttle_user`: the person the signal names as its subject is throttled. */
export function useThrottleUser(signalId: string): UseMutationResult<SecuritySignalReview, Error, ThrottleInput> {
  const refresh = useRefresh();
  return useMutation({
    mutationFn: async (input: ThrottleInput): Promise<SecuritySignalReview> =>
      unwrapBody(
        await actOnSecuritySignal(signalId, 'throttle_user', {
          reason_code: input.reasonCode,
          duration_seconds: input.durationSeconds,
          requests_per_min: input.requestsPerMin,
        }),
      ) as SecuritySignalReview,
    onSuccess: refresh,
  });
}
