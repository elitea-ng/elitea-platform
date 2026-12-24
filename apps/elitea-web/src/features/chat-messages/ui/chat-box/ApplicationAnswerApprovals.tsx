/**
 * The approval area of one answer: the derived buckets (reference
 * `useApplicationAnswerState.hooks.js:273-352`) and the `AnswerApprovals`
 * render with its card factories. Split out of `ApplicationAnswer.tsx` for
 * the §3.5 file-length budget.
 */
import type { ReactNode } from 'react';
import { useCallback, useMemo } from 'react';

import { t } from '@/shared/i18n';

import { buildHitlBuckets, groupToolkitAuthorizationActions } from '../../lib/approvalBuckets';
import { getSubAgentInstanceKey } from '../../lib/executionHierarchy';
import { isWaitingLedgerKind, type WaitCardRef } from '../../lib/externalWait';
import { useExternalWaits } from '../../model/useExternalWaits';
import { buildStaticPauseCards } from '../../lib/staticPauseCards';
import type { SubAgentGroupable } from '../../lib/subAgentGrouping';
import type { HitlInterrupt, HitlResumePayload } from '../chat-hitl-actions/ChatHitlActions';
import type { ApplicationAnswerContinuation, ApplicationAnswerStaticPause } from './ApplicationAnswer.types';
import { AuthorizationCard, authorizationRequestId } from './ApplicationAnswerAuthorization';
import { AnswerApprovals } from './AnswerApprovals';
import { ExternalWaitCard } from './ExternalWaitCard';
import { StaticPauseCard } from './StaticPauseCard';
import type { ProjectId } from '@elitea/client-core/ids';

interface ApprovalModelInput {
  readonly hitlInterrupt: unknown;
  readonly hitlInterrupts: readonly unknown[] | undefined;
  readonly toolActions: readonly SubAgentGroupable[];
  readonly authRequiredActions: readonly SubAgentGroupable[];
  readonly staticPause: ApplicationAnswerStaticPause | undefined;
}

/** Per-interrupt sign-in cards render in the authorization section, as the reference places authorization. */
function isLedgerAuth(interrupt: HitlInterrupt): boolean {
  return interrupt.ledger_kind === 'delegated_auth';
}

/** Everything the answer derives about its pending cards. */
export function useAnswerApprovalModel({ hitlInterrupt, hitlInterrupts, toolActions, authRequiredActions, staticPause }: ApprovalModelInput) {
  const effective = useMemo<readonly HitlInterrupt[]>(() => {
    const list = Array.isArray(hitlInterrupts) && hitlInterrupts.length > 0 ? hitlInterrupts : hitlInterrupt ? [hitlInterrupt] : [];
    return list as readonly HitlInterrupt[];
  }, [hitlInterrupt, hitlInterrupts]);
  // A queued/decided card is hidden once its decision is recorded; the rest stay answerable.
  const visibleHitlInterrupts = useMemo(() => effective.filter((interrupt) => !interrupt.hidden), [effective]);
  const hitlBuckets = useMemo(
    () => buildHitlBuckets(visibleHitlInterrupts.filter((interrupt) => !isLedgerAuth(interrupt)), toolActions),
    [visibleHitlInterrupts, toolActions],
  );
  const ledgerAuthorizationBuckets = useMemo(
    () => buildHitlBuckets(visibleHitlInterrupts.filter(isLedgerAuth), toolActions),
    [visibleHitlInterrupts, toolActions],
  );
  const authorizationBuckets = useMemo(() => groupToolkitAuthorizationActions(authRequiredActions, toolActions), [authRequiredActions, toolActions]);
  // Instances whose card is still owed an answer stop shimmering (`paused`).
  const pendingInstanceKeys = useMemo(
    () => new Set(effective.filter((interrupt) => !interrupt.decided).map((interrupt) => getSubAgentInstanceKey(interrupt as Readonly<Record<string, unknown>>)).filter(Boolean)),
    [effective],
  );
  const staticCards = useMemo(
    () => buildStaticPauseCards(staticPause?.pause, toolActions, t('features.chatMessages.staticPause.pipeline', 'Pipeline')),
    [staticPause?.pause, toolActions],
  );
  return { visibleHitlInterrupts, hitlBuckets, ledgerAuthorizationBuckets, authorizationBuckets, pendingInstanceKeys, staticCards };
}

type ApprovalModel = ReturnType<typeof useAnswerApprovalModel>;

/** @public Props for `ApplicationAnswerApprovals`. */
export interface ApplicationAnswerApprovalsProps {
  readonly model: ApprovalModel;
  readonly messageId: string;
  readonly onHitlResume?: ((payload: HitlResumePayload) => void) | undefined;
  readonly staticPause: ApplicationAnswerStaticPause | undefined;
  readonly authorization: Pick<ApplicationAnswerContinuation, 'onContinueMcpExecution' | 'renderAuthModal' | 'renderLedgerSignIn'>;
  readonly confirmation: ReactNode;
  /** What the "wait for CI" cards need of their surroundings: the project, and the answer's own Stop. */
  readonly externalWait?: ExternalWaitHost | undefined;
}

/** @public The surroundings of a "wait for CI" card. */
export interface ExternalWaitHost {
  readonly projectId?: ProjectId | undefined;
  /** Stops the answer (`ChatBox`'s `stopRun`); absent where the view cannot stop it. */
  readonly onStop?: ((messageId: string) => void) | undefined;
  readonly isStopping?: boolean | undefined;
}

/** The waiting cards of an answer that the wait list can name (a ledger card has its key). */
function waitingCardRefs(cards: readonly HitlInterrupt[]): readonly (WaitCardRef & { readonly interrupt_key: string })[] {
  return cards.flatMap((card) => (isWaitingLedgerKind(card.ledger_kind) && card.interrupt_key ? [{
    interrupt_key: card.interrupt_key,
    tool_call_id: card.tool_call_id,
    parent_agent_path: card.parent_agent_path,
  }] : []));
}

export function ApplicationAnswerApprovals({ model, messageId, onHitlResume, staticPause, authorization, confirmation, externalWait }: ApplicationAnswerApprovalsProps): ReactNode {
  const { hitlBuckets, ledgerAuthorizationBuckets, authorizationBuckets, staticCards, visibleHitlInterrupts } = model;
  const waitCards = useMemo(() => waitingCardRefs(visibleHitlInterrupts), [visibleHitlInterrupts]);
  const waits = useExternalWaits({ projectId: externalWait?.projectId, messageId, cards: waitCards });
  const onStop = externalWait?.onStop;
  const stop = useMemo(() => (onStop ? () => onStop(messageId) : undefined), [onStop, messageId]);
  const renderWaitingCard = useCallback((interrupt: HitlInterrupt): ReactNode => {
    const key = interrupt.interrupt_key ?? '';
    return (
      <ExternalWaitCard
        message={interrupt.message ?? ''}
        state={waits.stateOf(key)}
        onStop={stop}
        isStopping={externalWait?.isStopping}
        onCheck={() => waits.check(key)}
        onContinue={() => waits.continueNow(key)}
      />
    );
  }, [waits, stop, externalWait?.isStopping]);
  return (
    <AnswerApprovals
      authorizationBuckets={authorizationBuckets}
      renderAuthorizationCard={(action, index) => (
        <AuthorizationCard
          key={authorizationRequestId(action as SubAgentGroupable) ?? `authorization-${index}`}
          action={action as SubAgentGroupable}
          messageId={messageId}
          continuation={authorization}
        />
      )}
      confirmation={confirmation}
      hitlBuckets={hitlBuckets}
      ledgerAuthorizationBuckets={ledgerAuthorizationBuckets}
      renderAuthModal={authorization.renderAuthModal}
      renderLedgerSignIn={authorization.renderLedgerSignIn}
      onHitlResume={onHitlResume}
      renderWaitingCard={renderWaitingCard}
      extraBuckets={staticCards.buckets.filter((bucket) => !hitlBuckets.subAgents.some((hitl) => hitl.instanceKey === bucket.instanceKey))}
      extraCards={staticCards.cards.map((card) => ({
        key: card.key,
        instanceKey: card.instanceKey,
        node: (
          <StaticPauseCard
            nodeName={card.nodeName}
            disabled={!staticPause || staticPause.busy}
            error={staticPause?.error}
            onContinue={() => staticPause?.onContinue(card.pauseId)}
          />
        ),
      }))}
    />
  );
}
