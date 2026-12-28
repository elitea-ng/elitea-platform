/**
 * The run status above the composer (#3544), ported from the v1 chat's
 * `ChatStatusPill` (`EliteaUI` `src/[fsd]/features/chat/ui/chat-status-pill/ChatStatusPill.jsx`):
 * "Pipeline is running..." while an agent or pipeline answers, and "Pipeline
 * paused — waiting for your input..." while it waits at a pause. The person
 * whose turn it is sees it; a chat with a model only shows none.
 *
 * `chatStatusOf` picks the message that decides it, as v1's `statusSource`
 * did: a pause the reader owes an answer to wins over a running answer.
 */
import { useCallback, useRef, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import type { ChatMessage } from '@/features/chat-messages';
import { t } from '@/shared/i18n';

import { pendingCards } from './hooks/useChatBoxHandlers.hitlCards';

/** Below this width the paused label drops the entity name, as v1's did. */
const NARROW_WIDTH = 320;

type ChatStatusEntity = 'agent' | 'pipeline';

interface ChatRunStatus {
  readonly kind: 'running' | 'paused';
  readonly entity: ChatStatusEntity;
}

const PIPELINE_PAUSES: ReadonlySet<unknown> = new Set(['pipeline_hitl', 'pipeline_static']);

function isOwnTurn(message: ChatMessage, history: readonly ChatMessage[], userId: string | undefined): boolean {
  // An empty id is a reader not loaded yet: like no id, it hides nobody's turn.
  if (message.role !== 'assistant' || !message.questionId || !userId) return true;
  const question = history.find((item) => item.id === message.questionId);
  return question?.userId === undefined || question.userId === userId;
}

function isRunningAnswer(message: ChatMessage): boolean {
  return message.role === 'assistant' && Boolean(message.isStreaming || message.isLoading || message.isRegenerating);
}

/**
 * The status to show, or `undefined` for none. `entity` is the target's kind;
 * a pause card of a pipeline node, or a message the stream marked as a
 * pipeline run, makes it a pipeline whatever the target says.
 */
export function chatStatusOf(
  history: readonly ChatMessage[],
  options: { readonly userId: string | undefined; readonly entity: ChatStatusEntity | undefined },
): ChatRunStatus | undefined {
  const paused = history.findLast((message) => pendingCards(message).length > 0);
  const source = paused && isOwnTurn(paused, history, options.userId)
    ? paused
    : history.findLast((message) => isRunningAnswer(message) && isOwnTurn(message, history, options.userId));
  if (!source) return undefined;
  const pipelinePause = pendingCards(source).some((card) => PIPELINE_PAUSES.has(card['guardrail_type']));
  const entity = pipelinePause || source.isPipeline ? 'pipeline' : options.entity;
  if (!entity) return undefined;
  return { kind: source === paused ? 'paused' : 'running', entity };
}

function statusLabel(status: ChatRunStatus, narrow: boolean): string {
  if (status.kind === 'paused') {
    if (narrow) return t('widgets.chatBox.status.waitingNarrow', 'Waiting for your input...');
    return status.entity === 'pipeline'
      ? t('widgets.chatBox.status.pipelinePaused', 'Pipeline paused — waiting for your input...')
      : t('widgets.chatBox.status.agentPaused', 'Agent paused — waiting for your input...');
  }
  return status.entity === 'pipeline'
    ? t('widgets.chatBox.status.pipelineRunning', 'Pipeline is running...')
    : t('widgets.chatBox.status.agentRunning', 'Agent is running...');
}

function PauseGlyph(): ReactNode {
  return (
    <Box component="svg" viewBox="0 0 16 16" aria-hidden sx={{ width: 16, height: 16 }}>
      <rect x="4" y="3" width="3" height="10" rx="1" fill="currentColor" />
      <rect x="9" y="3" width="3" height="10" rx="1" fill="currentColor" />
    </Box>
  );
}

/** Tracks whether the pill's container is narrower than `NARROW_WIDTH`. */
function useNarrowParent(): readonly [boolean, (node: HTMLElement | null) => void] {
  const [narrow, setNarrow] = useState(false);
  const observer = useRef<ResizeObserver | null>(null);
  const ref = useCallback((node: HTMLElement | null) => {
    observer.current?.disconnect();
    observer.current = null;
    const parent = node?.parentElement;
    if (!parent || typeof ResizeObserver === 'undefined') return;
    const next = new ResizeObserver((entries) => {
      for (const entry of entries) setNarrow(entry.contentRect.width < NARROW_WIDTH);
    });
    next.observe(parent);
    observer.current = next;
  }, []);
  return [narrow, ref];
}

export function ChatBoxStatusPill({ status }: { readonly status: ChatRunStatus | undefined }): ReactNode {
  const [narrow, ref] = useNarrowParent();
  if (!status) return null;
  return (
    <Box
      ref={ref}
      component="output"
      aria-live="polite"
      data-testid="chat-run-status-pill"
      data-status={status.kind}
      sx={(theme: Theme) => ({
        display: 'flex',
        alignItems: 'center',
        gap: 1,
        alignSelf: 'center',
        width: 'fit-content',
        maxWidth: '100%',
        mx: 'auto',
        mb: 1,
        px: 1.5,
        py: 0.5,
        borderRadius: theme.vars.shape.radiusPill,
        backgroundColor: theme.vars.palette.role.selected,
        color: theme.vars.palette.role.primaryText,
      })}
    >
      {status.kind === 'paused' ? <PauseGlyph /> : <CircularProgress aria-hidden size={14} thickness={5} color="inherit" />}
      <Typography variant="labelSmall" component="span" sx={{ minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
        {statusLabel(status, narrow)}
      </Typography>
    </Box>
  );
}
