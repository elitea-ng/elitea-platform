/**
 * The blocked notices of one answer (ADR-0058 decision 10): the failure frame's notice at once, replaced by the
 * notices route's answer (which adds the reference, and the control's name when the tenant allows it) when the turn
 * settles; whether they explain the failure, so the generic error is left out; and the old non-refusal notices
 * (redacted, warned). The chat's answers use it (`AnswerGuardrails`), and so do the desktop's transcripts: a cloud
 * thread's answer and a local turn whose host passed a gateway refusal (E6.4, E6.5).
 */
import type { BlockedNotice } from '@elitea/client-core/stream';

import type { RunGuardrailNotice } from '@/shared/api/generated/model';

import { answerBlockedNotices, isRefusalNotice, noticesExplainFailure } from '../lib/answerBlockedNotices';
import { useGuardrailNotices } from './useGuardrailNotices';

interface AnswerNoticeSource {
  readonly projectId: string | undefined;
  /** The run the route is asked for: the answer's execution (or task) id. */
  readonly runId: string | undefined;
  /** The turn has ended: nothing is streaming or loading. */
  readonly settled: boolean;
  readonly failed: boolean;
  readonly failureCode: string | undefined;
  /** The notice the failure itself carried (a failure frame's, or the one a local turn's refusal code means). */
  readonly frame: BlockedNotice | undefined;
  /** The answer streamed in this session (a settled live answer may carry a redaction or a warning). */
  readonly live: boolean;
}

interface AnswerNotices {
  readonly blocked: readonly BlockedNotice[];
  /** The old notices that are no refusal (redacted, warned). */
  readonly others: readonly RunGuardrailNotice[];
  /** A blocked notice explains why the turn failed: the generic error is left out. */
  readonly explained: boolean;
}

export function useAnswerBlockedNotices(source: AnswerNoticeSource): AnswerNotices {
  const { failed, failureCode } = source;
  const found = useGuardrailNotices({
    projectId: source.projectId, runId: source.runId, settled: source.settled, failed,
    failureCode, framed: source.frame !== undefined, live: source.live,
  });
  const frame = failed ? source.frame : undefined;
  const blocked = answerBlockedNotices(frame, { blocked: found.blockedNotices, old: found.notices });
  return {
    blocked,
    others: found.notices.filter((notice) => !isRefusalNotice(notice)),
    explained: failed && noticesExplainFailure(frame, blocked, failureCode),
  };
}
