/**
 * Data layer of the signal drawer's triage and evidence (ADR-0058 decision
 * 9 and decision 7; E5.5b issue 2670, E5.4b issue 2669). Every call goes
 * through the GENERATED fetchers; this module peels the transport envelope.
 *
 *   PUT  /admin/security_signals/{signal_id}/review             security.signals.review
 *   POST /admin/security_signals/{signal_id}/actions/{action}   security.signals.review
 *        (suspend_agent also needs safety.suspend)
 *   POST /admin/evidence_references/administration/resolve      runs.evidence.read, central
 *   POST /admin/security_signals/administration/reidentify      security.signals.reidentify
 *   POST /elitea_core/evidence_references/prompt_lib/{id}/resolve  runs.evidence.read in the project
 *   GET  /elitea_core/run_steps/prompt_lib/{id}/{run_id}        runs.evidence.read in the project
 *
 * A review or an action refreshes the signal's detail, the list and the
 * overview counts (a false positive leaves them). The note goes in the
 * request body only; this module never logs it, nor the reference, nor the
 * reason. A re-identified person is the mutation's answer only: never in the
 * query cache, a URL or a log line.
 */
import { useMutation, useQuery, useQueryClient, type UseMutationResult, type UseQueryResult } from '@tanstack/react-query';

import {
  actOnSecuritySignal,
  reidentifySecuritySignalSubject,
  resolveCentralEvidenceReference,
  reviewSecuritySignal,
} from '@/shared/api/generated/admin/admin';
import { listRunSteps, resolveProjectEvidenceReference } from '@/shared/api/generated/applications/applications';
import type {
  AccessReasonCode,
  EvidenceReferenceContent,
  RunStep,
  SecuritySignalReidentification,
  SecuritySignalReidentifyRequest,
  SecuritySignalReview,
  SecuritySignalReviewRequest,
} from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';
import type { ProjectId } from '@elitea/client-core/ids';

export type { AccessReasonCode, EvidenceReferenceContent, RunStep, SecuritySignalReidentification, SecuritySignalReview };

/** The states a review sets, and its reason codes (`SecuritySignalReviewRequest`). */
export const REVIEW_STATES = ['acknowledged', 'resolved', 'false_positive'] as const;
export const REVIEW_REASONS = ['expected_activity', 'test_traffic', 'detector_error', 'confirmed_abuse', 'other'] as const;
/** The reason codes of an evidence read (`AccessReasonCode`). */
export const ACCESS_REASONS = ['incident_investigation', 'user_report', 'legal_request', 'routine_review', 'other'] as const;
/** The reason codes of a re-identification: the access reasons and `legal_hold`, which names a hold. */
export const REIDENTIFY_REASONS = [...ACCESS_REASONS, 'legal_hold'] as const;
/** Where the person stands in the signal (`SecuritySignalReidentifyRequest.role`). */
export type ReidentifyRole = SecuritySignalReidentifyRequest['role'];
/** The server's bound on a note, in characters. */
export const NOTE_MAX = 500;

export type ReviewState = (typeof REVIEW_STATES)[number];
export type ReviewReason = (typeof REVIEW_REASONS)[number];
/** The response actions of the drawer (throttle_user takes bounds: `useThrottleUser` below). */
export type DrawerAction = 'suspend_agent' | 'open_user' | 'false_positive';

/** The prefixes of every read a triage changes: the list and its pages, the detail, the overview. */
const SIGNAL_READS = ['/admin/security_signals', '/elitea_core/security_signals/'] as const;

function refreshSignals(queryClient: ReturnType<typeof useQueryClient>): Promise<void> {
  return queryClient.invalidateQueries({
    predicate: (query) => {
      const head = query.queryKey[0];
      return typeof head === 'string' && SIGNAL_READS.some((prefix) => head.startsWith(prefix));
    },
  });
}

/** A note as the server takes it: absent when empty. */
function noteOf(note: string): { note?: string } {
  return note === '' ? {} : { note };
}

export interface ReviewInput {
  readonly state: ReviewState;
  readonly reasonCode: ReviewReason;
  readonly note: string;
}

/** `PUT .../review`: set the state with a reason; the reads are refreshed (started, not awaited). */
export function useReviewSignal(signalId: string): UseMutationResult<SecuritySignalReview, Error, ReviewInput> {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (input: ReviewInput): Promise<SecuritySignalReview> => {
      const body: SecuritySignalReviewRequest = { state: input.state, reason_code: input.reasonCode, ...noteOf(input.note) };
      return unwrapBody(await reviewSecuritySignal(signalId, body)) as SecuritySignalReview;
    },
    onSuccess: () => { void refreshSignals(queryClient); },
  });
}

export interface ActionInput {
  readonly action: DrawerAction;
  readonly reasonCode: ReviewReason;
  readonly note: string;
}

/**
 * `POST .../actions/{action}`: one response; the reads are refreshed. The
 * refresh is started, not awaited: the caller's confirm dialog closes when
 * the server has recorded the action, not after the list, the detail and
 * the overview have all been read again.
 */
export function useSignalAction(signalId: string): UseMutationResult<SecuritySignalReview, Error, ActionInput> {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (input: ActionInput): Promise<SecuritySignalReview> =>
      unwrapBody(
        await actOnSecuritySignal(signalId, input.action, { reason_code: input.reasonCode, ...noteOf(input.note) }),
      ) as SecuritySignalReview,
    onSuccess: () => { void refreshSignals(queryClient); },
  });
}

interface ThrottleInput {
  readonly reasonCode: ReviewReason;
  readonly durationSeconds: number;
  readonly requestsPerMin: number;
}

/**
 * `POST .../actions/throttle_user` (E5.14c, issue 2677): the person the
 * signal names as its subject is throttled; it needs `llm.policy.manage` as
 * well. The signal reads and the response list are refreshed.
 */
export function useThrottleUser(signalId: string): UseMutationResult<SecuritySignalReview, Error, ThrottleInput> {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (input: ThrottleInput): Promise<SecuritySignalReview> =>
      unwrapBody(
        await actOnSecuritySignal(signalId, 'throttle_user', {
          reason_code: input.reasonCode,
          duration_seconds: input.durationSeconds,
          requests_per_min: input.requestsPerMin,
        }),
      ) as SecuritySignalReview,
    onSuccess: () => {
      void refreshSignals(queryClient);
      // The Responses tab lists the throttle this starts.
      void queryClient.invalidateQueries({ queryKey: ['/admin/security_signal_responses'] });
    },
  });
}

export interface EvidenceReadInput {
  /** The signal's `signal.evidence.ref`: a capability, sent in the body only. */
  readonly reference: string;
  /** Required centrally; optional for a project member. */
  readonly reasonCode: AccessReasonCode | undefined;
}

/**
 * Follows the signal's reference: through the project route when the
 * caller reads evidence as a member of `projectId`, otherwise the central
 * route (which needs a reason). The answer is the referenced side only, as
 * served; never kept in the query cache.
 */
export function useResolveEvidence(
  projectId: ProjectId | undefined,
): UseMutationResult<EvidenceReferenceContent, Error, EvidenceReadInput> {
  return useMutation({
    mutationFn: async (input: EvidenceReadInput): Promise<EvidenceReferenceContent> => {
      const body = { reference: input.reference, ...(input.reasonCode === undefined ? {} : { reason_code: input.reasonCode }) };
      const response =
        projectId === undefined
          ? await resolveCentralEvidenceReference(body)
          : await resolveProjectEvidenceReference(String(projectId), body);
      return unwrapBody(response) as EvidenceReferenceContent;
    },
  });
}

/** The first page of a run's steps, and whether the run has more. */
export interface RunStepPage {
  readonly steps: readonly RunStep[];
  readonly more: boolean;
}

/** The run's step list (seq, kind, digests, sizes; never content), first page. */
export function useRunSteps(projectId: ProjectId | undefined, runId: string | undefined): UseQueryResult<RunStepPage, Error> {
  const enabled = projectId !== undefined && runId !== undefined;
  return useQuery({
    queryKey: ['/elitea_core/run_steps/prompt_lib', projectId, runId, 'evidence-panel'],
    enabled,
    queryFn: async ({ signal }): Promise<RunStepPage> => {
      const body = unwrapBody(await listRunSteps(String(projectId), String(runId), undefined, { signal })) as
        | { steps?: unknown; next_after_seq?: unknown }
        | undefined;
      if (!Array.isArray(body?.steps)) throw new Error('run steps: the answer holds no steps list');
      return { steps: body.steps as RunStep[], more: typeof body.next_after_seq === 'number' };
    },
  });
}

export interface ReidentifyInput {
  readonly role: ReidentifyRole;
  readonly reasonCode: AccessReasonCode;
  /** The hold a `legal_hold` reason names; undefined for any other reason. */
  readonly holdId: string | undefined;
}

/**
 * `POST .../administration/reidentify`: the person behind one pseudonym of
 * the signal, with a stated reason. The answer is the caller's only: a
 * mutation result, never put in the query cache, and dropped from the
 * mutation cache as soon as no component observes it (`gcTime: 0`).
 */
export function useReidentify(signalId: string): UseMutationResult<SecuritySignalReidentification, Error, ReidentifyInput> {
  return useMutation({
    gcTime: 0,
    mutationFn: async (input: ReidentifyInput): Promise<SecuritySignalReidentification> => {
      const body: SecuritySignalReidentifyRequest = {
        signal_id: signalId,
        role: input.role,
        reason_code: input.reasonCode,
        ...(input.holdId === undefined ? {} : { hold_id: input.holdId }),
      };
      return unwrapBody(await reidentifySecuritySignalSubject(body)) as SecuritySignalReidentification;
    },
  });
}

