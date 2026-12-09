import { useRef, type KeyboardEvent, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import ButtonBase from '@mui/material/ButtonBase';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { visibleStateKeyCount, type PipelineStateMeta } from '../../lib/pipelineStateView';
import { buildStaticPauseCards } from '../../lib/staticPauseCards';
import type { ExecutionRunNode } from '../../lib/transcriptRuns';
import { ChatHitlActions, type HitlInterrupt, type HitlResumePayload } from '../chat-hitl-actions/ChatHitlActions';
import type { ApplicationAnswerStaticPause } from './ApplicationAnswer.types';
import { StaticPauseCard } from './StaticPauseCard';

export type PipelineViewerTab = 'execution' | 'state';

export interface PipelineViewerTabsProps {
  readonly activeTab: PipelineViewerTab;
  readonly onChangeTab: (tab: PipelineViewerTab) => void;
  readonly pipelineState: Readonly<Record<string, unknown>> | undefined;
  readonly pipelineStateMeta?: PipelineStateMeta | undefined;
}

const TAB_ORDER: readonly PipelineViewerTab[] = ['execution', 'state'];

function tabButtonSx(selected: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    position: 'relative',
    border: 'none',
    background: 'transparent',
    px: 1,
    py: 0.5,
    cursor: 'pointer',
    ...(theme.typography.fontFamily !== undefined ? { fontFamily: theme.typography.fontFamily } : {}),
    ...(theme.typography.labelSmall.fontSize !== undefined ? { fontSize: theme.typography.labelSmall.fontSize } : {}),
    fontWeight: 500,
    color: selected ? theme.vars.palette.role.text : theme.vars.palette.role.textMuted,
    fontVariantNumeric: 'tabular-nums',
    '&:hover': { color: theme.vars.palette.role.text },
    ...(selected
      ? {
          '&::after': {
            content: '""',
            position: 'absolute',
            insetInline: 0,
            insetBlockEnd: 0,
            borderBlockEnd: `2px solid ${theme.vars.palette.role.signal}`,
          },
        }
      : {}),
  });
}

/**
 * Accessible WAI-ARIA `role="tablist"` (`Execution` | `State (N)`) with
 * `::after` `border-block-end` active indicator, arrow-key navigation,
 * roving `tabIndex`, and no `aria-controls` coupling.
 */
export function PipelineViewerTabs({ activeTab, onChangeTab, pipelineState, pipelineStateMeta }: PipelineViewerTabsProps): ReactNode {
  const execRef = useRef<HTMLButtonElement | null>(null);
  const stateRef = useRef<HTMLButtonElement | null>(null);
  const visibleCount = visibleStateKeyCount(pipelineState, pipelineStateMeta);

  const handleKeyDown = (event: KeyboardEvent<HTMLButtonElement>): void => {
    const currentIndex = TAB_ORDER.indexOf(activeTab);
    let nextIndex: number | undefined;
    if (event.key === 'ArrowRight') nextIndex = (currentIndex + 1) % TAB_ORDER.length;
    else if (event.key === 'ArrowLeft') nextIndex = (currentIndex - 1 + TAB_ORDER.length) % TAB_ORDER.length;
    else if (event.key === 'Home') nextIndex = 0;
    else if (event.key === 'End') nextIndex = TAB_ORDER.length - 1;
    if (nextIndex === undefined) return;
    event.preventDefault();
    const nextTab = TAB_ORDER[nextIndex]!;
    onChangeTab(nextTab);
    (nextTab === 'execution' ? execRef : stateRef).current?.focus();
  };

  return (
    <Box
      role="tablist"
      aria-label={t('features.chatMessages.pipelineViewerTabs', 'Pipeline views')}
      data-testid="chat-pipeline-viewer-tablist"
      sx={(theme: Theme) => ({
        display: 'flex',
        alignItems: 'center',
        gap: 0.5,
        borderBottom: `1px solid ${theme.vars.palette.role.border}`,
        pt: 0.5,
      })}
    >
      <ButtonBase
        ref={execRef}
        disableRipple
        role="tab"
        aria-selected={activeTab === 'execution'}
        tabIndex={activeTab === 'execution' ? 0 : -1}
        data-testid="chat-pipeline-tab-execution"
        onClick={() => onChangeTab('execution')}
        onKeyDown={handleKeyDown}
        sx={tabButtonSx(activeTab === 'execution')}
      >
        {t('features.chatMessages.pipelineTabExecution', 'Execution')}
      </ButtonBase>
      <ButtonBase
        ref={stateRef}
        disableRipple
        role="tab"
        aria-selected={activeTab === 'state'}
        tabIndex={activeTab === 'state' ? 0 : -1}
        data-testid="chat-pipeline-tab-state"
        onClick={() => onChangeTab('state')}
        onKeyDown={handleKeyDown}
        sx={tabButtonSx(activeTab === 'state')}
      >
        {t('features.chatMessages.pipelineTabState', 'State ({{count}})', { count: visibleCount })}
      </ButtonBase>
    </Box>
  );
}

export interface PipelineViewerInlineGuardrailsProps {
  readonly activeRun: ExecutionRunNode;
  readonly staticPause?: ApplicationAnswerStaticPause | undefined;
  readonly staticPauseMessageId?: string | undefined;
  readonly hideHitlActions?: boolean | undefined;
  readonly onHitlResume?: ((payload: HitlResumePayload) => void) | undefined;
}

/** Returns matching inline static-pause cards for `activeRun` using exact run ID equality. */
export function resolveInlineStaticPauseCards(
  activeRun: ExecutionRunNode,
  staticPause: ApplicationAnswerStaticPause | undefined,
  staticPauseMessageId: string | undefined,
) {
  const staticMatch = Boolean(staticPause && (!staticPauseMessageId || staticPauseMessageId === activeRun.messageId));
  if (!staticMatch) return [];
  return buildStaticPauseCards(staticPause?.pause, activeRun.rawActions ?? [], activeRun.name).cards.filter((card) =>
    card.instanceKey === ''
      ? activeRun.tier === 0
      : activeRun.id === card.instanceKey || activeRun.id === `${activeRun.messageId}::${card.instanceKey}`,
  );
}

/** Renders scoped HITL / static-pause guardrails inline inside the active run's transcript pane. */
export function PipelineViewerInlineGuardrails({
  activeRun,
  staticPause,
  staticPauseMessageId,
  hideHitlActions = false,
  onHitlResume,
}: PipelineViewerInlineGuardrailsProps): ReactNode {
  if (hideHitlActions) return null;
  const interrupts = (activeRun.pendingInterrupts ?? []) as readonly HitlInterrupt[];
  const staticCards = resolveInlineStaticPauseCards(activeRun, staticPause, staticPauseMessageId);

  if (interrupts.length === 0 && staticCards.length === 0) return null;

  return (
    <Box data-testid="chat-transcript-inline-guardrails" sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      {interrupts.map((interrupt, index) => (
        <ChatHitlActions
          key={interrupt.interrupt_id ?? interrupt.tool_call_id ?? `viewer-hitl-${index}`}
          hitlInterrupt={interrupt}
          disabled={!onHitlResume}
          {...(interrupt.tool_call_id !== undefined ? { toolCallId: interrupt.tool_call_id } : {})}
          {...(interrupt.interrupt_id !== undefined ? { interruptId: interrupt.interrupt_id } : {})}
          onHitlResume={onHitlResume}
        />
      ))}
      {staticCards.map((card) => (
        <StaticPauseCard
          key={card.key}
          nodeName={card.nodeName}
          disabled={!staticPause || staticPause.busy}
          error={staticPause?.error}
          onContinue={() => staticPause?.onContinue(card.pauseId)}
        />
      ))}
    </Box>
  );
}
