/**
 * How a turn failed, folded into the turn's view: the host's `error` event (a local turn) or a cloud answer's
 * failure, with the blocked notices shown in its place (ADR-0058 decision 10), and a commit that did not land after
 * `done` (`commit_failed`), until a retry saves it.
 */
import type { BlockedNotice } from '@elitea/client-core/stream';
import type { AgentEvent, TurnErrorPayload } from '@/shared/desktop/workspaceIpc';

/** A turn's error, and the blocked notices the page already knows for it. */
export interface TurnErrorView extends TurnErrorPayload {
  notices?: readonly BlockedNotice[];
}

/** The part of a turn's view these events change. */
export interface FailureView {
  /**
   * Why the turn failed. `notices`: the blocked notices shown in its place, when the page already knows them (the
   * cloud frame's notice, or the notices route's answer); without them a gateway refusal's notice is built from the
   * code (`turnBlockedNotices`).
   */
  error?: TurnErrorView;
  /** The turn's commit (after `done`) did not land: "Retry" sends it again. */
  commitFailed?: { executionId: string; code: string; message: string; seq: number };
}

type CommitFailedEvent = Extract<AgentEvent, { kind: 'commit_failed' }>;

/** `view` with the commit failure `event` reports. */
export function withCommitFailed<V extends FailureView>(view: V, event: CommitFailedEvent): V {
  const { execution_id: executionId, code, message } = event.payload;
  return { ...view, commitFailed: { executionId, code, message, seq: event.seq } };
}

/** `view` without a commit failure a retry has since saved (the retry saved everything up to `savedThrough`). */
export function withoutSaved<V extends FailureView>(view: V, savedThrough: number | undefined): V {
  if (view.commitFailed === undefined || savedThrough === undefined || view.commitFailed.seq > savedThrough) return view;
  const { commitFailed: _saved, ...rest } = view;
  return rest as V;
}
