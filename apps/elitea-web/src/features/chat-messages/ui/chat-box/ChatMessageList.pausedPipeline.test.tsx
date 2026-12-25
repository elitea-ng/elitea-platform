/**
 * #3544: a pipeline run that waits at its `hitl` node, in a chat whose target
 * is not known to be a pipeline (the conversation's participant row is still
 * loading, or the pipeline was picked in a plain chat). The pause card is the
 * only pipeline signal such a turn has: no node ran before the pause.
 *
 * The run details must open during the pause, list the node the run waits
 * at as In progress, and offer Stop.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ThemeProvider } from '@mui/material/styles';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import type { ChatMessage } from '../../lib/convertMessagesToChatHistory';
import { buildTranscriptRuns } from '../../lib/transcriptRuns';
import { ChatMessageList } from './ChatMessageList';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const question: ChatMessage = { id: 'q1', role: 'user', name: 'Reader', content: 'Refund order 2001 for 12 EUR', createdAt: '2026-12-10T10:00:00Z' };

/** What the stream leaves on the answer at the pause (`chatStreamInterruptFrames.ts`): not streaming, one card. */
function pausedAnswer(guardrailType: string): ChatMessage {
  return {
    id: 'a1',
    role: 'assistant',
    name: 'QA5-pj4-hitl',
    content: '',
    createdAt: '2026-12-10T10:00:01Z',
    questionId: 'q1',
    isStreaming: false,
    hitlInterrupts: [
      {
        interrupt_id: 'int-1',
        guardrail_type: guardrailType,
        node_name: 'Review',
        message: 'Review: Refund order 2001 for 12 EUR',
        available_actions: ['approve', 'edit', 'reject'],
      },
    ],
  } as ChatMessage;
}

function renderList(history: readonly ChatMessage[], onStopRun: (messageId: string) => void) {
  Element.prototype.scrollIntoView = vi.fn();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <ChatMessageList chatHistory={history} userId="6" projectId={'00000007-0000-4000-8001-000000000000'} steering={{ enabled: true, onStopRun }} continuation={{ onHitlResume: vi.fn() }} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

describe('a pipeline run paused at its hitl node (#3544)', () => {
  it('is a pipeline run that needs you, with the node it waits at In progress', () => {
    const [run] = buildTranscriptRuns([question, pausedAnswer('pipeline_hitl')]);
    expect(run).toMatchObject({ isPipeline: true, status: 'needs_you', messageId: 'a1' });
    expect(run?.steps.map((step) => [step.kind, step.name, step.status])).toEqual([['waiting', 'Review', 'processing']]);
  });

  it('lists no waiting step for a tool approval inside a pipeline run', () => {
    const answer = { ...pausedAnswer('sensitive_tool'), isPipeline: true } as ChatMessage;
    const [run] = buildTranscriptRuns([question, answer]);
    expect(run?.status).toBe('needs_you');
    expect(run?.steps.filter((step) => step.kind === 'waiting')).toEqual([]);
  });

  it('is not a pipeline run when an agent asks the question', () => {
    expect(buildTranscriptRuns([question, pausedAnswer('clarifying_question')])).toEqual([]);
  });

  it('opens the run details during the pause: the waiting step, and Stop', () => {
    const onStopRun = vi.fn();
    renderList([question, pausedAnswer('pipeline_hitl')], onStopRun);

    fireEvent.click(screen.getByTestId('chat-runs-toggle-btn'));
    const viewer = screen.getByTestId('chat-transcript-viewer');
    expect(within(viewer).getByText('Needs you')).toBeInTheDocument();
    const step = within(viewer).getByTestId('chat-transcript-step-row');
    expect(step).toHaveTextContent('Review');
    expect(step).toHaveTextContent('In progress');

    fireEvent.click(within(viewer).getByTestId('chat-pipeline-stop-button'));
    expect(onStopRun).toHaveBeenCalledWith('a1');
  });
});
