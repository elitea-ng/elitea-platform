import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen } from '@testing-library/react-native';
import type { ReactNode } from 'react';

import { toChatMessages } from '@/features/chat/messageModel';
import { leftOutToolkitReasons, skippedForAnswer, skippedOfFrame } from '@/features/chat/skippedNotice';
import { PersistedMessage } from '@/features/chat/ThreadRows';
import type { ToolStep } from '@/features/chat/toolActivity';
import { INITIAL_TURN, reduceTurn } from '@/features/chat/turnReducer';
import { gid } from '@/test/ids';

jest.mock('expo-router', () => ({ router: { push: jest.fn(), dismissTo: jest.fn() } }));

/** What the worker names when a toolkit's credential was deleted (#4028), and one tool it did not serve. */
const SKIPPED = {
  items: [
    { kind: 'toolkit', name: 'Jira', type: 'jira', reason_code: 'toolkit.credential_unavailable', reason: 'The credential of this toolkit was deleted.' },
    { kind: 'tool', name: 'artifact.index_data', reason_code: 'tool.unsupported', reason: 'This tool is not available yet' },
  ],
};

function step(extra: Partial<ToolStep> = {}): ToolStep {
  return {
    id: 's1',
    name: 'search_issues',
    displayName: null,
    toolkit: 'github',
    parentAgent: null,
    status: 'done',
    startedAt: null,
    endedAt: null,
    inputs: null,
    inputsTruncated: false,
    output: null,
    outputTruncated: false,
    partial: false,
    error: null,
    chunks: null,
    ...extra,
  };
}

function wrap(children: ReactNode) {
  return <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>;
}

const answerDetail = (meta: Record<string, unknown>) => ({
  participants: [
    { id: gid(1), entity_name: 'user', entity_meta: { id: gid(9) } },
    { id: gid(2), entity_name: 'dummy', meta: { name: 'Model' } },
  ],
  message_groups: [
    {
      id: gid(11),
      uuid: 'a1',
      author_participant_id: gid(2),
      created_at: '2026-12-17T10:00:00Z',
      meta,
      message_items: [{ item_type: 'text_message', order_index: 0, item_details: { content: 'Here is what I found.' } }],
    },
  ],
});

describe('the skipped capabilities of a turn (#4044)', () => {
  it('is read from the answering agent own frame, not a sub-agent one', async () => {
    const own = { type: 'agent_start', response_metadata: { skipped_capabilities: SKIPPED } };
    const child = { type: 'agent_start', response_metadata: { skipped_capabilities: SKIPPED, metadata: { parent_agent_name: 'helper' } } };
    expect(skippedOfFrame(own as never)).toBe(SKIPPED);
    expect(skippedOfFrame(child as never)).toBeUndefined();
    const turn = reduceTurn(INITIAL_TURN, { kind: 'node', node: own as never });
    expect(turn.skipped).toBe(SKIPPED);
    expect(turn.phase).toBe('streaming');
  });

  it('names a single tool only when the reply called it (#4051)', async () => {
    expect(skippedForAnswer(SKIPPED, [step()]).items.map((i) => i.name)).toEqual(['Jira']);
    expect(skippedForAnswer(SKIPPED, [step({ name: 'index_data', toolkit: 'artifact' })]).items.map((i) => i.name)).toEqual(['Jira', 'artifact.index_data']);
  });

  it('keeps the stored list on the answer, which the old model dropped', async () => {
    const [message] = toChatMessages(answerDetail({ skipped_capabilities: SKIPPED }) as never);
    expect(message.skippedCapabilities).toBe(SKIPPED);
  });

  it('shows the notice under the answer with the toolkit and the reason', async () => {
    const [message] = toChatMessages(answerDetail({ skipped_capabilities: SKIPPED }) as never);
    await render(
      wrap(
        <PersistedMessage message={message} tools={[]} onOpenTool={() => {}} highlight={{ people: [], agents: [] }} opening={null} onOpenFile={null} onActions={() => {}} online={false} />,
      ),
    );
    expect(screen.getByText('Some tools were not available in this reply')).toBeTruthy();
    expect(screen.getByText('Toolkit Jira (jira): The credential of this toolkit was deleted.')).toBeTruthy();
    // The uncalled tool is not named.
    expect(screen.queryByText(/artifact\.index_data/)).toBeNull();
  });

  it('shows no notice when the turn left nothing out', async () => {
    const [message] = toChatMessages(answerDetail({}) as never);
    await render(
      wrap(
        <PersistedMessage message={message} tools={[]} onOpenTool={() => {}} highlight={{ people: [], agents: [] }} opening={null} onOpenFile={null} onActions={() => {}} online={false} />,
      ),
    );
    expect(screen.queryByTestId('skipped-capabilities-notice')).toBeNull();
  });

  it('gives the participants sheet the reason of each left-out toolkit, by name', async () => {
    expect([...leftOutToolkitReasons(SKIPPED)]).toEqual([['Jira', 'The credential of this toolkit was deleted']]);
    expect(leftOutToolkitReasons(undefined).size).toBe(0);
  });
});
