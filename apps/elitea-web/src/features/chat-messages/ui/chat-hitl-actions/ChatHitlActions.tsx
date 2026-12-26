/**
 * Port of `apps/elitea-ui/src/[fsd]/features/chat/ui/chat-hitl-actions/
 * ChatHitlActions.jsx` — the inline card a paused agent run waits on: a
 * generic approval card, a sensitive-tool authorization card, or the
 * clarifying-question controls of an `ask_user` pause.
 *
 * Every branch keeps an outer `data-testid="chat-hitl-actions"` wrapper
 * (`display: contents`, so it adds no box) for the existing e2e locators; the
 * baseline's own test ids sit on the visible panel inside it.
 */
import type { ReactNode } from 'react';
import { useId, useState } from 'react';

import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import Typography from '@mui/material/Typography';

import type { SkillScriptConfirmationDetail } from '@/entities/message/lib/wire';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { CheckedIcon } from '@/shared/ui/icons/checked-icon';
import { RejectIcon } from '@/shared/ui/icons/reject-icon';
import { Markdown } from '@/shared/ui/Markdown';

import { isWaitingLedgerKind, NO_WAIT_STATE } from '../../lib/externalWait';
import type { HitlQuestion } from '../../lib/hitlInterrupts';
import { ExternalWaitCard } from '../chat-box/ExternalWaitCard';

import { AnswerQuestionsControl } from './AnswerQuestionsControl';
import { BlockWithCommentControl } from './BlockWithCommentControl';
import {
  buttonContainerSx,
  clarifyingContainerSx,
  containerSx,
  messageSx,
  paramKeySx,
  paramListSx,
  paramRowSx,
  paramsHeaderSx,
  paramsWrapperSx,
  paramValueSx,
  primaryTextSx,
  secondaryTextSx,
  sensitiveActionBlockSx,
  sensitiveContainerSx,
  sensitivePolicySx,
  sensitiveTitleSx,
} from './ChatHitlActions.styles';
import { SensitiveSkillProvenance } from './SensitiveSkillProvenance';
import { EditControl } from './EditControl';
import type { ToolkitId } from '@elitea/client-core/ids';

const SENSITIVE_PARAM_MASK = '***';
const SENSITIVE_GUARDRAIL_TYPES = new Set(['sensitive_tool', 'parallel_sensitive_tools']);
const ANSWER_ACTION = 'answer';
const BLOCK_WITH_COMMENT_ACTION = 'block_with_comment';

/**
 * @public The payload `ChatHitlActions` resumes a paused agent with.
 *
 * `answer` carries the clarification answers as a JSON-encoded `value` — the
 * ONE action whose value is not free prose. `buildHitlContinueBody` parses it
 * back into the structured `hitl_value` the continuation route canonicalises
 * (`currentHITLValue`, agentexecution/route.go).
 */
export interface HitlResumePayload {
  /** `continue`, `authorize` and `skip` come only from per-interrupt ledger cards (`AnswerApprovals`). */
  readonly action: 'approve' | 'reject' | 'edit' | 'block_with_comment' | 'answer' | 'continue' | 'authorize' | 'skip';
  readonly value?: string | undefined;
  readonly toolCallId?: string | undefined;
  readonly interruptId?: string | undefined;
  /** FU-250: the delegated grant's opaque store reference an `authorize` is sent with; never a token. */
  readonly credentialRef?: string | undefined;
}

/** The HITL interrupt data shared by every `ChatHitlActions` branch. */
export interface HitlInterrupt {
  readonly message?: string;
  readonly tool_name?: string;
  readonly toolkit_name?: string;
  readonly available_actions?: readonly string[];
  readonly decided?: boolean;
  readonly queued?: boolean;
  readonly hidden?: boolean;
  readonly tool_call_id?: string;
  readonly interrupt_id?: string;
  /** `sensitive_tool` / `parallel_sensitive_tools` switch to the authorization-card branch. */
  readonly guardrail_type?: string;
  /** The clarifying questions of an `ask_user` pause (`guardrail_type: 'clarifying_question'`). */
  readonly questions?: readonly HitlQuestion[];
  readonly action_label?: string;
  readonly tool_args?: unknown;
  readonly policy_message?: string;
  /** Where the call goes, for example `github: acme/widgets`; the card shows it when the tool has a target. */
  readonly resolved_target?: string;
  readonly node_name?: string;
  /** Per-interrupt ledger cards only (`lib/fanoutFrames.ts`): the card kind and an auth card's server. */
  readonly ledger_kind?: string;
  /** The ledger card's key, and the agent tiers above it: a "wait for CI" card is matched to its wait by them. */
  readonly interrupt_key?: string;
  readonly parent_agent_path?: readonly { readonly name: string }[];
  readonly server_url?: string;
  /** FU-250: a delegated-auth ledger card's frozen toolkit. */
  readonly toolkit_id?: ToolkitId;
  readonly toolkit_type?: string;
  /** Untrusted cross-project skill script provenance emitted on `sensitive_tool` pauses. */
  readonly skill_script_confirmation?: SkillScriptConfirmationDetail;
}

/** @public Props for `ChatHitlActions`. */
export interface ChatHitlActionsProps {
  readonly hitlInterrupt: HitlInterrupt;
  /** The tool call id the resume is routed by. */
  readonly toolCallId?: string;
  /** The interrupt id the resume is routed by, when the pause carries one. */
  readonly interruptId?: string;
  readonly onHitlResume?: ((payload: HitlResumePayload) => void) | undefined;
  /** Disables every control — e.g. once the pause is decided. Visibility is the parent's call. */
  readonly disabled?: boolean;
}

/**
 * Collapsible `tool_args` list. Values the server masked (the literal `'***'`)
 * are rendered as-is; everything else is stringified for display.
 */
function SensitiveToolParams({ toolArgs }: { readonly toolArgs: unknown }): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const contentId = useId();

  const paramEntries = toolArgs !== null && typeof toolArgs === 'object' ? Object.entries(toolArgs) : [];
  if (paramEntries.length === 0) return null;

  const toggle = (): void => setExpanded((prev) => !prev);

  return (
    <Box sx={paramsWrapperSx}>
      <Box
        component="button"
        type="button"
        sx={paramsHeaderSx}
        onClick={toggle}
        aria-expanded={expanded}
        aria-controls={contentId}
      >
        <Typography variant="labelSmall" sx={paramKeySx}>
          {t('features.chatMessages.hitl.parameters', 'Parameters')} {expanded ? '▾' : '▸'}
        </Typography>
      </Box>
      <Collapse in={expanded} id={contentId}>
        <Box sx={paramListSx}>
          {paramEntries.map(([key, value]) => (
            <Box key={key} sx={paramRowSx}>
              <Typography variant="labelSmall" sx={paramKeySx}>
                {key}:
              </Typography>
              <Typography variant="labelSmall" sx={paramValueSx}>
                {value === SENSITIVE_PARAM_MASK
                  ? SENSITIVE_PARAM_MASK
                  : String(typeof value === 'object' ? JSON.stringify(value) : value)}
              </Typography>
            </Box>
          ))}
        </Box>
      </Collapse>
    </Box>
  );
}

interface CardHandlers {
  readonly disabled: boolean;
  readonly onApprove: () => void;
  readonly onReject: () => void;
  readonly onBlockWithComment: ((comment: string) => void) | undefined;
}

/** The sensitive-tool authorization card (`guardrail_type` branch). */
function SensitiveToolCard({
  hitlInterrupt,
  disabled,
  onApprove,
  onReject,
  onBlockWithComment,
}: CardHandlers & { readonly hitlInterrupt: HitlInterrupt }): ReactNode {
  return (
    <Box data-testid="sensitive-action-panel" sx={sensitiveContainerSx}>
      <Typography variant="headingSmall" sx={sensitiveTitleSx}>
        {t('features.chatMessages.hitl.sensitiveTitle', '⚠️ Sensitive Action Authorization Required')}
      </Typography>
      <Box sx={sensitiveActionBlockSx}>
        <Typography variant="bodySmall" sx={secondaryTextSx}>
          {t('features.chatMessages.hitl.aboutToPerform', 'Agent is about to perform:')}
        </Typography>
        <Typography variant="headingSmall" sx={primaryTextSx}>
          {hitlInterrupt.action_label ||
            hitlInterrupt.tool_name ||
            t('features.chatMessages.hitl.unknownAction', 'Unknown action')}
        </Typography>
      </Box>
      {hitlInterrupt.skill_script_confirmation && (
        <SensitiveSkillProvenance detail={hitlInterrupt.skill_script_confirmation} />
      )}
      {hitlInterrupt.resolved_target && (
        <Typography variant="bodySmall" sx={secondaryTextSx} data-testid="sensitive-action-target">
          {t('features.chatMessages.hitl.target', 'Goes to: {{target}}', { target: hitlInterrupt.resolved_target })}
        </Typography>
      )}
      {Boolean(hitlInterrupt.tool_args) && <SensitiveToolParams toolArgs={hitlInterrupt.tool_args} />}
      {hitlInterrupt.policy_message && (
        <Typography variant="bodySmall" sx={sensitivePolicySx}>
          {hitlInterrupt.policy_message}
        </Typography>
      )}
      <Box sx={buttonContainerSx}>
        <BaseBtn
          data-testid="sensitive-action-authorize-button"
          variant="positive"
          startIcon={<CheckedIcon />}
          onClick={onApprove}
          disabled={disabled}
        >
          {t('features.chatMessages.hitl.authorize', 'Authorize')}
        </BaseBtn>
        <BaseBtn
          data-testid="sensitive-action-block-button"
          variant="alarm"
          startIcon={<RejectIcon />}
          onClick={onReject}
          disabled={disabled}
        >
          {t('features.chatMessages.hitl.block', 'Block')}
        </BaseBtn>
        {onBlockWithComment && (
          <BlockWithCommentControl
            onSubmit={onBlockWithComment}
            disabled={disabled}
            triggerTestId="sensitive-action-block-with-comment-button"
            textareaTestId="sensitive-action-block-comment-input"
            submitTestId="sensitive-action-block-comment-submit-button"
          />
        )}
      </Box>
    </Box>
  );
}

/** The generic approval card: Approve, Edit, Reject, Block with Comment — the baseline's order. */
function GenericHitlCard({
  hitlInterrupt,
  actions,
  disabled,
  onApprove,
  onReject,
  onBlockWithComment,
  onEdit,
}: CardHandlers & {
  readonly hitlInterrupt: HitlInterrupt;
  readonly actions: readonly string[];
  readonly onEdit: (value: string) => void;
}): ReactNode {
  const message = hitlInterrupt.message?.trim()
    ? hitlInterrupt.message
    : t('features.chatMessages.hitl.defaultMessage', 'Here are some results. Choose the action to proceed.');
  return (
    <Box data-testid="chat-hitl-actions-panel" sx={containerSx}>
      <Markdown sx={messageSx} renderHtml={false}>{message}</Markdown>
      <Box sx={buttonContainerSx}>
        {actions.includes('approve') && (
          <BaseBtn
            data-testid="chat-hitl-approve-button"
            variant="positive"
            startIcon={<CheckedIcon />}
            onClick={onApprove}
            disabled={disabled}
          >
            {t('features.chatMessages.hitl.approve', 'Approve')}
          </BaseBtn>
        )}
        {actions.includes('edit') && <EditControl onSubmit={onEdit} disabled={disabled} />}
        {actions.includes('reject') && (
          <BaseBtn
            data-testid="chat-hitl-reject-button"
            variant="alarm"
            startIcon={<RejectIcon />}
            onClick={onReject}
            disabled={disabled}
          >
            {t('features.chatMessages.hitl.reject', 'Reject')}
          </BaseBtn>
        )}
        {onBlockWithComment && <BlockWithCommentControl onSubmit={onBlockWithComment} disabled={disabled} />}
      </Box>
    </Box>
  );
}

/** `ChatHitlActions` — the inline card for a paused agent run. */
export function ChatHitlActions({
  hitlInterrupt,
  toolCallId,
  interruptId,
  onHitlResume,
  disabled = false,
}: ChatHitlActionsProps): ReactNode {
  if (!hitlInterrupt) return null;
  // A wait for something outside the chat (CI) or a kind this build does not know: never an answer button.
  if (isWaitingLedgerKind(hitlInterrupt.ledger_kind)) {
    return <ExternalWaitCard message={hitlInterrupt.message ?? ''} state={NO_WAIT_STATE} />;
  }

  const actions = hitlInterrupt.available_actions ?? ['approve', 'reject'];
  const resume = (action: HitlResumePayload['action'], value?: string): void =>
    onHitlResume?.({ action, ...(value === undefined ? {} : { value }), toolCallId, interruptId });
  const handleApprove = (): void => resume('approve');
  const handleReject = (): void => resume('reject');
  /**
   * #950 (ELITEA-1013): `reject` refuses a value and `block_with_comment`
   * REQUIRES one (`agentexecution/continue.go`'s `validCurrentHITLDecision`),
   * so a blank comment is sent as the plain reject it is. A comment travels
   * unchanged (not trimmed) whenever there is one.
   */
  const handleBlockWithComment = actions.includes(BLOCK_WITH_COMMENT_ACTION)
    ? (comment: string): void => {
        if (comment.trim() === '' && actions.includes('reject')) {
          handleReject();
          return;
        }
        resume('block_with_comment', comment);
      }
    : undefined;

  let card: ReactNode;
  if (actions.includes(ANSWER_ACTION) || hitlInterrupt.guardrail_type === 'clarifying_question') {
    card = (
      <Box sx={clarifyingContainerSx}>
        {hitlInterrupt.message?.trim() && <Markdown sx={messageSx} renderHtml={false}>{hitlInterrupt.message}</Markdown>}
        <AnswerQuestionsControl
          questions={hitlInterrupt.questions ?? []}
          disabled={disabled}
          onSubmit={(value) => resume('answer', value)}
        />
      </Box>
    );
  } else if (hitlInterrupt.guardrail_type !== undefined && SENSITIVE_GUARDRAIL_TYPES.has(hitlInterrupt.guardrail_type)) {
    card = (
      <SensitiveToolCard
        hitlInterrupt={hitlInterrupt}
        disabled={disabled}
        onApprove={handleApprove}
        onReject={handleReject}
        onBlockWithComment={handleBlockWithComment}
      />
    );
  } else {
    card = (
      <GenericHitlCard
        hitlInterrupt={hitlInterrupt}
        actions={actions}
        disabled={disabled}
        onApprove={handleApprove}
        onReject={handleReject}
        onBlockWithComment={handleBlockWithComment}
        onEdit={(value) => resume('edit', value)}
      />
    );
  }

  return (
    <Box data-testid="chat-hitl-actions" sx={{ display: 'contents' }}>
      {card}
    </Box>
  );
}
