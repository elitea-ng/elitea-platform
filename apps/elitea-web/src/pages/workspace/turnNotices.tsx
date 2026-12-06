/**
 * A failed turn's blocked notices with the notices route's answer (ADR-0058 decision 10, E6.4 and E6.5).
 *
 * The transcript shows a refusal's notice at once: a cloud answer's failure frame notice, or the one a local turn's
 * gateway refusal code means (with the host's stage and reference). When the turn has ended, the guardrail notices
 * route is asked once with the turn's run (a cloud answer's execution id, a local turn's `execution_id` from the
 * host), by the chat's own rules (`useAnswerBlockedNotices`): its typed notice of the same kind replaces the first,
 * adding the control's name only when the tenant allows it. Without an answer the first notice stays, with no
 * control name.
 */
import type { ComponentProps, ReactNode } from 'react';

import { gatewayRefusalNotice } from '@elitea/client-core/stream';

import { useAnswerBlockedNotices } from '@/features/chat-messages';
import type { TurnTranscript } from '@/features/workspace';

type TurnView = ComponentProps<typeof TurnTranscript>['view'];

/** `view`, its error's notices replaced by what the notices route said, once the turn has ended. */
export function useTurnRouteNotices(view: TurnView, projectId: string | undefined): TurnView {
  const error = view.error;
  const frame = error === undefined ? undefined : (error.notices?.[0] ?? gatewayRefusalNotice(error));
  const answer = useAnswerBlockedNotices({
    projectId,
    runId: error?.execution_id,
    settled: view.phase !== 'running',
    failed: error !== undefined,
    failureCode: error?.code,
    frame,
    // A turn that did not fail has no refusal to explain: the route is not asked for it.
    live: false,
  });
  if (error === undefined || !answer.explained || answer.blocked.length === 0) return view;
  return { ...view, error: { ...error, notices: answer.blocked } };
}

/** Renders `children` with the turn's view after the notices route answered (a hook needs a component per turn). */
export function WithRouteNotices({ view, projectId, children }: {
  view: TurnView;
  projectId: string | undefined;
  children: (view: TurnView) => ReactNode;
}): ReactNode {
  return children(useTurnRouteNotices(view, projectId));
}
