/**
 * #4929: an answer asked for in the run's last permitted step says the agent used all its steps. A person who may
 * edit the agent is also told where the limit is set.
 */
import { screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { HttpResponse, http } from 'msw';
import type { ReactElement, ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import type { MessageGroupWire } from '@/entities/message/lib/wire';

import { convertMessagesToChatHistory, type ChatMessage } from '../../lib/convertMessagesToChatHistory';
import { answeredAtStepLimit } from '../../lib/unattendedMarks';
import { ApplicationAnswer } from './ApplicationAnswer';

const BASE = '/api/v2';
const PROJECT = '00000007-0000-4000-8001-000000000000';
const at = '2026-12-31T10:00:00Z';

function serve(granted: readonly string[]): void {
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () =>
      HttpResponse.json(granted.map((name) => ({ name, enabled: true }))),
    ),
  );
}

function withClient(children: ReactNode): ReactElement {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

function renderAnswer(answer: Partial<ChatMessage>) {
  const message = { id: 'answer-1', content: 'What I found so far.', createdAt: at, ...answer } as unknown as ChatMessage;
  return renderWithTheme(withClient(<ApplicationAnswer answer={message} messageId={message.id} feedback={{ projectId: PROJECT }} />));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('the note of an answer given at the step limit', () => {
  it('shows under the live answer whose final frame carries step_limit_answered', async () => {
    serve([]);
    renderAnswer({ responseMetadata: { step_limit_answered: true } });
    expect(await screen.findByTestId('chat-message-step-limit-answered')).toHaveTextContent('This agent used all its steps, so the answer may be incomplete.');
  });

  it('shows under a reloaded chat, from the stored message meta', async () => {
    serve([]);
    const rows = [
      { id: '00000020-0000-4000-8001-000000000000', role: 'user', content: 'Find it.', created_at: at },
      { id: '00000021-0000-4000-8001-000000000000', role: 'assistant', reply_to_id: '00000020-0000-4000-8001-000000000000', content: 'What I found so far.', created_at: at, meta: { step_limit_answered: true } },
    ] as unknown as readonly MessageGroupWire[];
    const [, answer] = convertMessagesToChatHistory(rows, []);
    expect(answer).toMatchObject({ stepLimitAnswered: true });
    renderAnswer(answer as Partial<ChatMessage>);
    expect(await screen.findByTestId('chat-message-step-limit-answered')).toBeInTheDocument();
  });

  it('does not show for an answer without the flag', async () => {
    serve([]);
    const rows = [
      { id: '00000030-0000-4000-8001-000000000000', role: 'user', content: 'Find it.', created_at: at },
      { id: '00000031-0000-4000-8001-000000000000', role: 'assistant', reply_to_id: '00000030-0000-4000-8001-000000000000', content: 'Done.', created_at: at, meta: {} },
    ] as unknown as readonly MessageGroupWire[];
    const [, answer] = convertMessagesToChatHistory(rows, []);
    expect(answeredAtStepLimit(answer as ChatMessage)).toBe(false);
    renderAnswer(answer as Partial<ChatMessage>);
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.queryByTestId('chat-message-step-limit-answered')).not.toBeInTheDocument();
  });

  it('does not take a step-limit stop of an unattended run for an answered limit', () => {
    expect(answeredAtStepLimit({ responseMetadata: { step_limit_reached: true } })).toBe(false);
    expect(answeredAtStepLimit({ stepLimitAnswered: true })).toBe(true);
  });

  it('tells a person who may edit the agent where the limit is set, and nobody else', async () => {
    serve(['models.applications.application.update']);
    const { unmount } = renderAnswer({ responseMetadata: { step_limit_answered: true } });
    expect(await screen.findByTestId('chat-message-step-limit-answered-edit')).toHaveTextContent('under Advanced');
    unmount();
    serve(['models.applications.applications.list']);
    renderAnswer({ responseMetadata: { step_limit_answered: true } });
    await screen.findByTestId('chat-message-step-limit-answered');
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.queryByTestId('chat-message-step-limit-answered-edit')).not.toBeInTheDocument();
  });
});
