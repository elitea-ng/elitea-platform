/**
 * Issue 3931: the "#" project picker had no highlighted row and no keys, so
 * Enter sent the typed "#val scribe" to the model. These tests type in the
 * real composer, wired as the chat wires it, and pin what each key does.
 */
import { useRef } from 'react';
import type { ComponentRef, ReactNode } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { act, fireEvent, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { NewChatInput } from '@/features/chat-input';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { SocketClientContext, createSocketClient } from '@/shared/api/socket/client';
import type { SocketIoFactory } from '@/shared/api/socket/client';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { participantsState } from './__mocks__/HashParticipantPopup.mock';
import { ChatBoxPopups, buildChatBoxPopupsProps } from './ChatBoxPopups';
import { useChatBoxState } from './hooks/useChatBoxState';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const IDLE = { participants: [], total: 0, isLoading: false, isFetching: false, isError: false, error: undefined };
const agentRow = (id: string, name: string) => ({ label: name, participantType: 'application', isPublic: false, data: { id, name } });
const SCRIBES = [agentRow('00000011-0000-4000-8001-000000000000', 'Val Scribe One'), agentRow('00000012-0000-4000-8001-000000000000', 'Val Scribe Two'), agentRow('00000013-0000-4000-8001-000000000000', 'Val Scribe Three')];

const onSend = vi.fn();
const onAddParticipant = vi.fn();

function Composer(): ReactNode {
  const chatInput = useRef<ComponentRef<typeof NewChatInput>>(null);
  const state = useChatBoxState({
    activeParticipant: undefined, participants: [], userId: '2', conversationStarters: [], isAgentsPage: false,
    chatInput, projectId: '00000007-0000-4000-8001-000000000000', activeParticipantVersions: undefined,
  });
  return (
    <>
      <ChatBoxPopups
        {...buildChatBoxPopupsProps({
          state, onChangeParticipant: undefined, existingParticipants: [], projectId: '00000007-0000-4000-8001-000000000000',
          onSelectUser: vi.fn(), onSelectTool: vi.fn(), onAddParticipant,
        })}
      />
      <NewChatInput
        ref={chatInput}
        agentEditor={{ activeParticipant: undefined, activeParticipantDetails: undefined, onSelectVersion: vi.fn(), variables: [], onChangeVariables: vi.fn() }}
        state={{ isLoading: false, disabledInput: false, isStreaming: false, disabledSend: false }}
        content={{ clearInputAfterSubmit: true }}
        callbacks={{ onSend, onNormalKeyDown: state.onNormalKeyDown, onInputChange: state.onInputChange }}
      />
    </>
  );
}

async function openComposer(): Promise<HTMLTextAreaElement> {
  const socket = { on: vi.fn(), off: vi.fn(), emit: vi.fn(), disconnect: vi.fn(), io: { on: vi.fn(), off: vi.fn() } };
  const socketClient = createSocketClient({ url: 'http://socket.test', ioFactory: (() => socket) as unknown as SocketIoFactory });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const rootRoute = createRootRoute({
    component: () => (
      <QueryClientProvider client={queryClient}>
        <SocketClientContext.Provider value={socketClient}>
          <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}><Composer /></ThemeProvider>
        </SocketClientContext.Provider>
      </QueryClientProvider>
    ),
  });
  const router = createRouter({ routeTree: rootRoute, history: createMemoryHistory({ initialEntries: ['/'] }), context: { auth: { getSelectedProjectId: () => '7' } } });
  render(<RouterProvider router={router} />);
  const input = await screen.findByTestId<HTMLTextAreaElement>('chat-message-input');
  await userEvent.click(input);
  return input;
}

const activeRows = (): (string | null)[] => screen.getAllByRole('option', { selected: true }).map((row) => row.textContent);

beforeEach(() => {
  onSend.mockClear();
  onAddParticipant.mockClear();
  participantsState.result = { ...IDLE, participants: SCRIBES };
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(http.all('/api/v2/*', () => HttpResponse.json({ rows: [], total: 0, items: [] })));
});

afterEach(() => {
  vi.useRealTimers();
  resetGeneratedClient();
});

describe('"#" project picker keys (issue 3931)', () => {
  it('highlights the only match, and Enter picks it instead of sending the text', async () => {
    participantsState.result = { ...IDLE, participants: SCRIBES.slice(0, 1) };
    const input = await openComposer();
    await userEvent.type(input, 'hello #val scribe');

    const row = screen.getByRole('option', { name: /Val Scribe One/ });
    expect(row).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('listbox', { name: 'Agents and pipelines' })).toContainElement(row);

    await userEvent.keyboard('{Enter}');
    expect(onAddParticipant).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ id: '00000011-0000-4000-8001-000000000000', name: 'Val Scribe One' }));
    expect(onSend).not.toHaveBeenCalled();
    expect(input).toHaveValue('hello ');
    expect(screen.queryByTestId('chat-hash-participant-popup')).not.toBeInTheDocument();
  });

  it('moves the highlight with the arrows, around both ends, and back to the first match on a new query', async () => {
    const input = await openComposer();
    await userEvent.type(input, '#val');
    expect(activeRows()).toEqual([expect.stringContaining('One')]);
    const [active, idle] = screen.getAllByRole('option').map((row) => getComputedStyle(row));
    expect(active?.backgroundColor).not.toBe(idle?.backgroundColor);
    expect(active?.outline).not.toBe(idle?.outline);
    await userEvent.keyboard('{ArrowUp}');
    expect(activeRows()).toEqual([expect.stringContaining('Three')]);
    await userEvent.keyboard('{ArrowDown}{ArrowDown}');
    expect(activeRows()).toEqual([expect.stringContaining('Two')]);
    await userEvent.keyboard(' ');
    expect(activeRows()).toEqual([expect.stringContaining('One')]);
    await userEvent.keyboard('{ArrowDown}{Enter}');
    expect(onAddParticipant).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ id: '00000012-0000-4000-8001-000000000000' }));
    expect(onSend).not.toHaveBeenCalled();
  });

  it('closes on Escape, and Enter then sends the text', async () => {
    const input = await openComposer();
    await userEvent.type(input, '#val{Escape}');
    expect(screen.queryByTestId('chat-hash-participant-popup')).not.toBeInTheDocument();
    await userEvent.keyboard('{Enter}');
    expect(onSend).toHaveBeenCalledOnce();
    expect(onAddParticipant).not.toHaveBeenCalled();
  });

  it('sends on Enter when nothing matches', async () => {
    participantsState.result = IDLE;
    const input = await openComposer();
    await userEvent.type(input, 'see #12');
    expect(screen.queryByRole('option')).not.toBeInTheDocument();
    await userEvent.keyboard('{Enter}');
    expect(onSend).toHaveBeenCalledOnce();
  });

  it('does not send while the matches load, and stops waiting when they never come', async () => {
    participantsState.result = { ...IDLE, isFetching: true };
    const input = await openComposer();
    vi.useFakeTimers();
    for (const key of '#val') fireEvent.keyDown(input, { key });
    fireEvent.change(input, { target: { value: '#val' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(onSend).not.toHaveBeenCalled();
    expect(input).toHaveValue('#val');

    act(() => { vi.advanceTimersByTime(3_000); });
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(onSend).toHaveBeenCalledOnce();
  });
});
