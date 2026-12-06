import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import type { BlockedNotice } from '@elitea/client-core/stream';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import type { ChatMessage } from '../../lib/convertMessagesToChatHistory.types';
import type { SubAgentGroupable } from '../../lib/subAgentGrouping';
import { buildTranscriptRuns } from '../../lib/transcriptRuns';
import { ApplicationAnswerThinking } from './ApplicationAnswerThinking';
import { TranscriptStepRow } from './TranscriptViewerRows';

/**
 * A refused tool call keeps its blocked notice in #3282's transcript (ADR-0058
 * E6.3): the action row (ActionView, behind the mapper's whitelist) and the
 * transcript viewer's step row both show it; a notice of a turn kind on a
 * tool action is not a tool notice and is dropped.
 */
const at = '2026-12-06T10:00:00Z';
const denied: BlockedNotice = { kind: 'tool_denied', reference: '0a1b2c3d4e5f60718293a4b5c6d7e8f9', reported: true };
const refused = (notice: unknown) => ({
  id: 't1', type: 'tool', name: 'search', status: 'error', isError: true, toolOutputs: 'refused',
  created_at: at, ended_at: at, timestamp: at, blockedNotice: notice,
});

describe('blocked notice in the transcript', () => {
  it('the action row shows the notice of a refused call', () => {
    renderWithTheme(<ApplicationAnswerThinking isStreaming actions={[refused(denied)] as unknown as SubAgentGroupable[]} />);
    const card = screen.getByTestId('blocked-notice');
    expect(card).toHaveAttribute('data-kind', 'tool_denied');
    expect(screen.getByTestId('blocked-notice-reference')).toHaveTextContent(denied.reference ?? '');
  });

  it('the action row drops a notice that is not a tool kind', () => {
    renderWithTheme(<ApplicationAnswerThinking isStreaming actions={[refused({ kind: 'budget_exceeded', reported: false })] as unknown as SubAgentGroupable[]} />);
    expect(screen.queryByTestId('blocked-notice')).toBeNull();
  });

  it('a sub-agent step carries the notice into the run, and its row shows it unexpanded', () => {
    const inner = {
      ...refused(denied), parent_agent_name: 'Sub', parent_agent_call_id: 'call-a',
      parent_agent_path: [{ name: 'Sub', call_id: 'call-a' }],
    };
    const message = { id: 'm1', role: 'assistant', content: '', toolActions: [inner] } as unknown as ChatMessage;
    const step = buildTranscriptRuns([message]).flatMap((run) => run.steps).find((s) => s.name === 'search');
    expect(step?.blockedNotice).toEqual(denied);

    renderWithTheme(<TranscriptStepRow step={step!} onInspect={vi.fn()} onOpenChild={vi.fn()} />);
    expect(screen.getByTestId('chat-transcript-step-toggle')).toHaveAttribute('aria-expanded', 'false');
    expect(screen.getByTestId('blocked-notice')).toHaveAttribute('data-kind', 'tool_denied');
  });
});
