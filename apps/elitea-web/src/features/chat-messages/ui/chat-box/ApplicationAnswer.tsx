/**
 * Ported from `apps/elitea-ui/src/[fsd]/features/chat/ui/chat-box/
 * ApplicationAnswer.jsx` — the main AI answer message row component.
 *
 * `answer` here is the full `ChatMessage` (unlike the baseline, whose
 * `answer` prop was just the content string with `message_items`/
 * `exception`/`toolActions`/etc. as separate sibling props) — so fields the
 * baseline read off separate props are read directly off `answer` here
 * (`answer.exception`, `answer.messageItems`, `answer.content`).
 * `toolActions`/`hitlInterrupt(s)`/the continue-execution callbacks stay
 * explicit props (matching the baseline's own `ChatMessageWrapper` design)
 * since they are conversation-level data/callbacks the render loop supplies,
 * not intrinsic to a single message. Related props are grouped into option
 * objects (`status`/`actions`/`tts`/`continuation`/`hitl`) to stay under the
 * §3.5 component-props budget — see sibling `ActionView.tsx`/`entities/agents`
 * for the same established grouping pattern elsewhere in this Wave.
 *
 * TTS highlighting applies only to `tts.speakingMessageId` (#625).
 * Other rows receive no range: the global offset is not scoped to a message.
 *
 * Canvas message items ARE rendered now (issue 853): `./AnswerMessageItems`
 * walks `message_items` in their stored order and mounts the ported `Canvas`
 * block — the transcript's opener — for every `canvas_message`. Before that,
 * this component filtered the items down to `text_message` alone, so a canvas
 * carved out of an answer showed the two halves of the text and dropped the
 * middle, with nothing anywhere on the chat surface able to open it again.
 * Still not ported: the References accordion, which was not part of this
 * round's scope.
 */
import type { ReactNode } from 'react';
import { useCallback, useEffect, useMemo } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { deriveSubAgentTypeByName } from '../../lib/approvalBuckets';
import { messageNodeRecoveryBinding } from '../../lib/nodeRecoveryBinding';
import { NodeRecoveryNotice } from './NodeRecoveryNotice';
import { SkippedCapabilitiesNotice } from './SkippedCapabilitiesNotice';
import { calledToolsOf, skippedCapabilitiesOf, withoutUncalledTools } from '../../lib/skippedCapabilities';
import { AnswerSources } from './AnswerSources';
import { GroundingIndicator } from './GroundingIndicator';
import { AnswerMarkers, StepLimitNotice } from './UnattendedMarkers';
import { answeredAtStepLimit, stoppedAtStepLimit } from '../../lib/unattendedMarks';
import { StepLimitAnsweredNotice } from './StepLimitAnsweredNotice';
import { appliedSkillActions, appliedSkillNames } from '../../lib/appliedSkills';
import { groundingOf } from '../../lib/grounding';
import { ApplicationAnswerActions } from './ApplicationAnswerActions';
import { answerRootSx, answerSurfaceSx, swarmAgentBadgeSx } from './ApplicationAnswer.styles';
import { ApplicationAnswerLoading } from './ApplicationAnswerLoading';
import { ApplicationAnswerApprovals, useAnswerApprovalModel } from './ApplicationAnswerApprovals';
import { AssistantCaption } from './MessageAvatar';
import { asDraft, ApplicationAnswerThinking } from './ApplicationAnswerThinking';
import { SwarmChildAnswers } from './SwarmChildAnswers';
import { matchSubAgentLanesToActions } from '../../lib/subAgentAnchors';
import { ChatContinue } from '../chat-continue/ChatContinue';
import { AskUserAnswerSummary } from '../chat-hitl-actions/AskUserAnswerSummary';
import { AnswerRememberedChips } from './AnswerRememberedChips';
import { ErrorTrace } from '../error-trace/ErrorTrace';
import { BudgetUsageLink } from '../error-trace/BudgetUsageLink';
import { CapOverrideAction } from '../error-trace/CapOverrideAction';
import { FailureReference } from '@/shared/ui/FailureReference';
import { ContinuationError } from '../error-trace/ContinuationError';
import { PersistedMessageTrace } from './PersistedMessageTrace';
import { hasPipelineStateContent, pipelineAnswerMeta } from '../../lib/pipelineStateView';
import { CloudSubAgents } from './CloudSubAgents';
import { AnswerContent } from './AnswerContent';
import { AnswerAttachments, resolveAnswerAttachments } from './AnswerAttachments';
import { AnswerGuardrails } from './AnswerGuardrails';
import { readAnswerItems } from './AnswerMessageItems';
import { delegationRefusalExplainsFailure } from '@/shared/lib/runtimeFailure';

import { GoalCheckNotice, RunBriefCard } from '@/entities/run-brief';
import { t } from '@/shared/i18n';
import { TOOL_ACTION_TYPES, ToolActionStatus } from '@/shared/lib/chat';

import type { SubAgentGroupable } from '../../lib/subAgentGrouping';

import type { ApplicationAnswerProps } from './ApplicationAnswer.types';

// `ApplicationAnswerProps` and the per-group prop interfaces it composes
// (`ApplicationAnswerStatus`/`ActionHandlers`/`Tts`/`Continuation`/
// `Feedback`/`Hitl`/`Author`) live in `./ApplicationAnswer.types` — split
// out purely to keep this file under the §3.5 file-length budget, same
// rationale as `NewChatInput.types.ts`. `features/chat-messages/index.ts`
// imports `ApplicationAnswerProps` directly from `./ApplicationAnswer.types`,
// not through this re-export, so there is no separate barrel entry to keep
// in sync here.
export type {
  ApplicationAnswerActionHandlers,
  ApplicationAnswerAuthor,
  ApplicationAnswerContinuation,
  ApplicationAnswerFeedback,
  ApplicationAnswerHitl,
  ApplicationAnswerProps,
  ApplicationAnswerStatus,
  ApplicationAnswerTts,
} from './ApplicationAnswer.types';

/**
 * `ApplicationAnswer` — renders an AI assistant's answer with markdown
 * content, tool actions (accordion), error traces, HITL/continue prompts,
 * and action buttons.
 *
 * Drawn as a chat reply: plain text on the page background, the full width
 * of the column, on the left — no card, no shadow, no `<mark> Elitea to
 * Message` caption line. The thinking / execution-details line comes first,
 * then the text, then the action row with the time at its end. Every reply is captioned
 * with its participant's mark and name (the model's, or a generic "Assistant").
 */
// eslint-disable-next-line eslint/complexity, eslint/max-lines-per-function -- integrates markdown/tool-actions/error-trace/HITL/continue/buttons; oxlint's complexity+max-lines are already disabled repo-wide for this directory (.oxlintrc.json)
export function ApplicationAnswer({
  answer,
  messageId,
  toolActions = [],
  isSpeakingMode = false,
  isLastMessage = false,
  author: { participantName, isSwarmChild = false, swarmAgentName = '', motion } = {},
  status: { isLoading = false, isStreaming = false, isRegenerating = false } = {},
  actions: { onCopy, onCopyText, onDelete, onRegenerate, onFork, shouldDisableRegenerate = false, onEditCanvas, selectedCodeBlockInfo, onCreateCanvasFromSelection, onOpenFileInCanvas, onOpenBuilderEntity } = {},
  tts: { onAutoSpeak, speakingMessageId, spokenRange } = {},
  continuation: { onContinueMcpExecution, onContinueTokenLimitExecution, renderAuthModal, renderLedgerSignIn, hideContinueButton = false } = {},
  hitl: { hitlInterrupt, hitlInterrupts, onHitlResume, staticPause, onStopRun, isStopping: isStoppingRun } = {},
  feedback: { projectId: feedbackProjectId, enabled: feedbackEnabled = true } = {},
}: ApplicationAnswerProps): ReactNode {
  const recovery = messageNodeRecoveryBinding(answer);
  const isProcessing = isLoading || isRegenerating || isStreaming;
  const isActivelyProcessing = isProcessing && !recovery;
  const isLoadingOrRegenerating = (isLoading || isRegenerating) && !recovery;
  const showFeedback = Boolean(feedbackProjectId) && feedbackEnabled && !isProcessing;
  const exception = answer.exception;
  const canRenderContent = !isLoadingOrRegenerating;
  // `spokenRange` is one global range, not scoped to a message id — it only
  // means something for the row TTS is CURRENTLY reading. Every other answer
  // row renders the same prop and must not highlight an unrelated offset.
  const currentSpokenRange = speakingMessageId === messageId ? spokenRange : undefined;
  const requiresConfirmationSignal = answer.requiresConfirmation;

  const { responseMetadata, skippedCapabilities: persistedSkipped, grounding: persistedGrounding } = answer;
  const grounding = useMemo(
    () => groundingOf({ responseMetadata, grounding: persistedGrounding }),
    [responseMetadata, persistedGrounding],
  );
  const skippedCapabilities = useMemo(
    () => withoutUncalledTools(skippedCapabilitiesOf({ responseMetadata, skippedCapabilities: persistedSkipped }), calledToolsOf(toolActions, answer.persistedTrace)),
    [responseMetadata, persistedSkipped, toolActions, answer.persistedTrace],
  );
  const items = useMemo(() => readAnswerItems(answer.messageItems), [answer.messageItems]);
  const hasAnswerAttachments = useMemo(
    () => resolveAnswerAttachments(answer.messageItems, toolActions, isProcessing).length > 0,
    [answer.messageItems, toolActions, isProcessing],
  );
  // A canvas counts as content: an answer that is nothing but a canvas would
  // otherwise render as an empty bubble. Which of `content` and the text items
  // actually carries the words is `./AnswerContent`'s subject.
  const hasTextContent = !!answer.content || items.length > 0;
  // #1098: a regeneration keeps the canvas and clears the words, so the
  // loader waits for WORDS, not for any item.
  const textItems = items.filter((item) => item.kind === 'text');
  const hasWords = !!answer.content || textItems.length > 0;

  /*
   * "Open as document" (issue #879) — the WHOLE answer carved into a
   * `document` canvas, not a range the reader highlighted. Only offered
   * before the answer has been split at all: once a canvas already exists
   * inside it (`items.length > 1`, or the lone item is itself a canvas), the
   * words for a create() are not one contiguous range any more, and this
   * button would ask the create route to carve a "selection" that spans a
   * canvas block it cannot serialise as text.
   */
  const soleItem = items.length === 1 ? items[0] : undefined;
  const wholeAnswerText = useMemo(() => {
    if (items.length > 1) return undefined;
    if (soleItem !== undefined) return soleItem.kind === 'text' ? soleItem.content : undefined;
    return answer.content;
  }, [items.length, soleItem, answer.content]);
  const wholeAnswerItemId = soleItem?.kind === 'text' ? soleItem.messageItemId : undefined;

  const onOpenAsDocument = useCallback(() => {
    const text = wholeAnswerText;
    if (!onCreateCanvasFromSelection || !text || text.trim() === '') return;
    onCreateCanvasFromSelection({
      messageGroupUuid: answer.id,
      selectedText: text,
      messageItemId: wholeAnswerItemId,
      kind: 'document',
      openAfterCreate: true,
    });
  }, [onCreateCanvasFromSelection, wholeAnswerText, wholeAnswerItemId, answer.id]);

  const { swarmChildActions, nonSwarmChildActions } = useMemo(() => {
    if (isProcessing) return { swarmChildActions: [] as readonly SubAgentGroupable[], nonSwarmChildActions: toolActions };
    const swarm = toolActions.filter((action) => asDraft(action).type === TOOL_ACTION_TYPES.SwarmChild);
    const others = toolActions.filter((action) => asDraft(action).type !== TOOL_ACTION_TYPES.SwarmChild);
    // The skills the run applied (#4091), ahead of the steps that used them.
    const applied = appliedSkillActions(appliedSkillNames({ responseMetadata, invokedSkills: answer.invokedSkills }), others[0] === undefined ? undefined : asDraft(others[0]));
    return { swarmChildActions: swarm, nonSwarmChildActions: [...applied, ...others] as readonly SubAgentGroupable[] };
  }, [toolActions, isProcessing, responseMetadata, answer.invokedSkills]);

  const subAgentTypeByName = useMemo(() => deriveSubAgentTypeByName(nonSwarmChildActions), [nonSwarmChildActions]);
  const { unmatchedLanes: fallbackSubAgents } = useMemo(() => matchSubAgentLanesToActions(nonSwarmChildActions, answer.subAgents), [nonSwarmChildActions, answer.subAgents]);
  const visibleRunBrief = !isProcessing && answer.runBrief?.state === 'pending' ? undefined : answer.runBrief;

  const authRequiredActions = useMemo(
    () => toolActions.filter((action) => asDraft(action).status === ToolActionStatus.actionRequired),
    [toolActions],
  );

  const approvals = useAnswerApprovalModel({ hitlInterrupt, hitlInterrupts, toolActions, authRequiredActions, staticPause });
  const { visibleHitlInterrupts, pendingInstanceKeys } = approvals;

  const onContinueWithConfirmation = useCallback(() => {
    onContinueTokenLimitExecution?.(messageId);
  }, [onContinueTokenLimitExecution, messageId]);

  /**
   * The time this answer's TEXT is from — `updated_at` when the row has been
   * rewritten, `created_at` otherwise (issue 975, and the reference SPA's own
   * `displayTime = updated_at || created_at`).
   *
   * A regeneration rewrites the answer row in place and keeps `created_at`, so
   * showing that field alone captioned brand-new text with the time the text
   * it REPLACED had arrived. The store stamps `updated_at` on every finalize;
   * this is the half that shows it.
   */
  const displayTime = answer.updatedAt || answer.createdAt;

  const handleAutoSpeak = useCallback(() => {
    onAutoSpeak?.(answer.content, messageId);
  }, [onAutoSpeak, answer.content, messageId]);

  // Auto-speak AI response in speaking mode when streaming/loading ends (last message only) — baseline: ApplicationAnswer.jsx:202-208.
  useEffect(() => {
    if (isSpeakingMode && isLastMessage && !isStreaming && !isLoading && hasTextContent) {
      onAutoSpeak?.(answer.content, messageId);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- fire only on the streaming/loading transition, matching baseline
  }, [isStreaming, isLoading]);

  const hasPipelineState = !isProcessing && hasPipelineStateContent(answer.pipelineState, answer.pipelineStateMeta);
  const shouldRenderAnswerBlock = hasTextContent || hasPipelineState || hasAnswerAttachments || !!exception || (authRequiredActions.length > 0 && !!onContinueMcpExecution) || (!!requiresConfirmationSignal && !!onContinueTokenLimitExecution) || visibleHitlInterrupts.length > 0 || approvals.staticCards.cards.length > 0 || !!recovery;

  const renderedContent = canRenderContent && (hasTextContent || hasPipelineState) ? (
    <AnswerContent
      content={answer.content}
      items={items}
      messageGroupUuid={answer.id}
      isStreaming={isStreaming && !recovery}
      spokenRange={currentSpokenRange}
      onEditCanvas={onEditCanvas}
      selectedCodeBlockInfo={selectedCodeBlockInfo}
      onCreateCanvasFromSelection={onCreateCanvasFromSelection}
      pipeline={pipelineAnswerMeta(answer)}
    />
  ) : null;
  const continuationFailed = !!exception && answer.failureCode === 'OUTPUT_CONTINUATION_EXHAUSTED';
  const partialOutput = textItems.length > 0 ? textItems.map((item) => item.content).join('\n\n') : answer.content;

  return (
    <Box
      data-testid="application-answer"
      sx={answerRootSx(isSwarmChild)}
    >
      {isSwarmChild && swarmAgentName ? (
        <Typography variant="labelSmall" sx={swarmAgentBadgeSx}>
          {swarmAgentName}
        </Typography>
      ) : (
        <AssistantCaption
          name={participantName || answer.authorName || t('features.chatMessages.assistantFallbackName', 'Assistant')}
          personaRole={answer.authorRole}
          iconUrl={answer.authorIconUrl}
          pack={answer.authorAvatarPack}
          messageClass={answer.messageClass}
          motion={motion}
        />
      )}
      <AnswerMarkers answer={answer} />
      <RunBriefCard value={visibleRunBrief} />

      {!isProcessing && toolActions.length === 0 && <PersistedMessageTrace value={answer.persistedTrace} />}

      {nonSwarmChildActions.length > 0 && (
        <ApplicationAnswerThinking
          actions={nonSwarmChildActions}
          isStreaming={isActivelyProcessing}
          workEndedAt={answer.llmEndedAt}
          subAgentTypeByName={subAgentTypeByName}
          pendingInstanceKeys={pendingInstanceKeys}
          subAgents={answer.subAgents}
          messageId={messageId}
        />
      )}

      <CloudSubAgents lanes={fallbackSubAgents} notices={answer.delegationNotices} />

      {!isProcessing && <SwarmChildAnswers actions={swarmChildActions} />}

      {!isProcessing && <SkippedCapabilitiesNotice skipped={skippedCapabilities} />}

      {shouldRenderAnswerBlock && (
        <Box
          data-testid={isLastMessage ? 'skill-test-last-response' : 'chat-answer-content'}
          sx={answerSurfaceSx(nonSwarmChildActions.length > 0 || !!exception)}
        >
          {recovery && <NodeRecoveryNotice binding={recovery} />}
          {canRenderContent && toolActions.length > 0 && <AskUserAnswerSummary toolActions={toolActions} />}
          {canRenderContent && <AnswerRememberedChips toolActions={toolActions} projectId={feedbackProjectId} applicationId={answer.authorApplicationId} agentName={participantName ?? answer.authorName} onOpenBuilderEntity={onOpenBuilderEntity} />}
          {continuationFailed ? (
            <ContinuationError error={exception} partialOutput={partialOutput}>
              {renderedContent}
            </ContinuationError>
          ) : (
            <>
              {renderedContent}
              <AnswerGuardrails answer={answer} projectId={feedbackProjectId} settled={!isProcessing}>
                {!!exception && !delegationRefusalExplainsFailure(answer.failureCode, answer.delegationNotices, exception) && <ErrorTrace error={exception} failureCode={answer.failureCode} />}
              </AnswerGuardrails>
              {!!exception && <BudgetUsageLink code={answer.failureCode} />}
              {!!exception && <CapOverrideAction projectId={feedbackProjectId} messageId={messageId} code={answer.failureCode} cap={answer.failureCap} />}
            </>
          )}

          {!!exception && <FailureReference messageId={messageId} code={answer.failureCode} supportRef={answer.taskId ?? answer.threadId} error={exception} />}

          <AnswerAttachments messageItems={answer.messageItems} toolActions={toolActions} isProcessing={isProcessing} projectId={feedbackProjectId} onOpenFileInCanvas={onOpenFileInCanvas} />

          <ApplicationAnswerApprovals
            model={approvals}
            messageId={messageId}
            onHitlResume={onHitlResume}
            staticPause={staticPause}
            externalWait={{ projectId: feedbackProjectId, onStop: onStopRun, isStopping: isStoppingRun }}
            authorization={{ onContinueMcpExecution, renderAuthModal, renderLedgerSignIn }}
            confirmation={!hideContinueButton && !!requiresConfirmationSignal ? (
              <ChatContinue
                requiresConfirmation
                message={requiresConfirmationSignal.message}
                disabled={!onContinueTokenLimitExecution}
                onContinue={onContinueWithConfirmation}
              />
            ) : null}
          />

          {isLoadingOrRegenerating &&
            !hasWords &&
            !exception &&
            nonSwarmChildActions.length === 0 &&
            visibleHitlInterrupts.length === 0 && (
              <ApplicationAnswerLoading isStreaming={isStreaming} />
            )}
        </Box>
      )}

      {!isProcessing && <AnswerSources answer={answer.content} toolActions={toolActions} />}
      {!isProcessing && grounding && <GroundingIndicator grounding={grounding} answer={answer.content} />}
      {!isProcessing && stoppedAtStepLimit(answer) && <StepLimitNotice />}
      {!isProcessing && answeredAtStepLimit(answer) && <StepLimitAnsweredNotice projectId={feedbackProjectId} />}
      {!isProcessing && <GoalCheckNotice check={answer.goalCheck} />}

      {shouldRenderAnswerBlock && (
        // Below the text (`ApplicationAnswerActions`' module doc), the time and
        // the "Using N memories" chip at its end.
        // #870's "Remember this" rides on the feedback gate (a resolved project
        // id, not still processing); `conversationId` is not yet threaded to
        // this row (no `ChatMessage` field carries it), so a memory saved here
        // has no `source_conversation_id` — informational-only provenance.
        <ApplicationAnswerActions
          alwaysVisible={isLastMessage}
          state={{
            hasContent: hasTextContent || hasPipelineState || !!exception,
            isProcessing,
            shouldDisableRegenerate: shouldDisableRegenerate || Boolean(recovery),
            hasSpeakableText: hasTextContent,
            isSpeaking: !!speakingMessageId,
          }}
          handlers={{
            onAutoSpeak: onAutoSpeak ? handleAutoSpeak : undefined,
            onCopy,
            onCopyText,
            onRegenerate,
            onFork,
            onDelete,
            onOpenAsDocument: onCreateCanvasFromSelection && wholeAnswerText && wholeAnswerText.trim() !== '' ? onOpenAsDocument : undefined,
          }}
          feedback={showFeedback ? { projectId: feedbackProjectId as string, messageId } : undefined}
          memoryContent={answer.content}
          meta={{ createdAt: displayTime, memoriesUsed: answer.memoriesUsed }}
        />
      )}
    </Box>
  );
}
