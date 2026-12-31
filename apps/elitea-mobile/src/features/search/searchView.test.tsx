import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, within } from '@testing-library/react-native';
import type { ReactElement } from 'react';
import { StyleSheet } from 'react-native';

import type { ChatListItem } from '@/features/chats/ConversationList';
import { SAMPLE_PROJECT_ID } from '@/features/designGallery/fixtures';
import { SAMPLE_PUBLIC_AGENTS } from '@/features/designGallery/secondaryFixtures';
import { CHATS_ON_DEVICE_NOTE, SearchView, type SearchViewProps } from '@/features/search/SearchView';
import { gid } from '@/test/ids';
import { sectionTitle } from '@/ui';

jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));
jest.mock('expo-router', () => ({ router: { push: jest.fn() } }));

const withQueries = (ui: ReactElement) => render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{ui}</QueryClientProvider>);

const CHATS: ChatListItem[] = [
  { id: gid(1), name: 'Lisbon trip planning', updated_at: '2026-12-28T10:00:00Z', age: '1d' },
  { id: gid(2), name: 'Budget review', updated_at: '2026-12-27T10:00:00Z', age: '2d', snippet: [{ text: 'the lisbon ', match: true }] },
];

function props(over: Partial<SearchViewProps> = {}): SearchViewProps {
  return {
    query: 'lisbon',
    chats: CHATS,
    agents: SAMPLE_PUBLIC_AGENTS.slice(0, 2),
    agentStatus: 'ready',
    projectId: SAMPLE_PROJECT_ID,
    onOpenChat: jest.fn(),
    onOpenAgent: jest.fn(),
    onRetryAgents: jest.fn(),
    ...over,
  };
}

describe('the Search tab results (docs/screens.md §3a)', () => {
  it('lists chats and Marketplace agents in two labelled groups, and each row opens its own screen', async () => {
    const p = props();
    await withQueries(<SearchView {...p} />);
    const chats = within(screen.getByTestId('chats-list'));
    expect(chats.getByText(sectionTitle('Chats'))).toBeTruthy();
    expect(chats.getByText(sectionTitle('Marketplace'))).toBeTruthy();
    // The chat rows are the Chats list's rows; the agent rows are the Marketplace list's rows.
    await fireEvent.press(screen.getByRole('button', { name: /^Lisbon trip planning/ }));
    expect(p.onOpenChat).toHaveBeenCalledWith(expect.objectContaining({ id: gid(1) }));
    await fireEvent.press(screen.getByTestId(`search-agent-${SAMPLE_PUBLIC_AGENTS[0].id}`));
    expect(p.onOpenAgent).toHaveBeenCalledWith(SAMPLE_PUBLIC_AGENTS[0]);
    expect(screen.getByTestId(`search-agent-${SAMPLE_PUBLIC_AGENTS[0].id}`).props.accessibilityHint).toBe("Opens the agent's details");
  });

  it('says honestly that the chats are searched on this device only', async () => {
    await withQueries(<SearchView {...props()} />);
    expect(screen.getByTestId('search-device-note')).toHaveTextContent(CHATS_ON_DEVICE_NOTE);
    expect(CHATS_ON_DEVICE_NOTE).toMatch(/on this device only/);
  });

  it('before anything is typed it says what is searched, and shows neither group', async () => {
    await withQueries(<SearchView {...props({ query: '', chats: [], agents: [], agentStatus: 'idle' })} />);
    expect(screen.getByRole('header', { name: 'Search chats and agents' })).toBeTruthy();
    expect(screen.getByText(/Chats are searched on this device only/)).toBeTruthy();
    expect(screen.queryByTestId('search-agents')).toBeNull();
  });

  it('with only agents found, says no chats were found on this device and still lists the agents', async () => {
    await withQueries(<SearchView {...props({ chats: [] })} />);
    expect(screen.getByTestId('search-no-chats')).toHaveTextContent('No chats found on this device.');
    expect(screen.getByTestId('search-agents')).toBeTruthy();
  });

  it('with nothing found anywhere says so once, with the device limit above it', async () => {
    await withQueries(<SearchView {...props({ chats: [], agents: [] })} />);
    expect(screen.getByRole('header', { name: 'Nothing found for “lisbon”' })).toBeTruthy();
    expect(screen.getByTestId('search-device-note')).toBeTruthy();
  });

  it('shows the Marketplace group while it searches, and a retry when it failed', async () => {
    const p = props({ agents: [], agentStatus: 'loading' });
    const view = await withQueries(<SearchView {...p} />);
    expect(screen.getByLabelText('Searching the Marketplace')).toBeTruthy();
    await view.rerender(<QueryClientProvider client={new QueryClient()}><SearchView {...p} agentStatus="error" /></QueryClientProvider>);
    await fireEvent.press(screen.getByRole('button', { name: 'Try again' }));
    expect(p.onRetryAgents).toHaveBeenCalledTimes(1);
  });

  it('leaves the Marketplace group out where the workspace does not offer it', async () => {
    await withQueries(<SearchView {...props({ agents: [], agentStatus: 'unavailable' })} />);
    expect(screen.queryByTestId('search-agents')).toBeNull();
    expect(screen.getByRole('button', { name: /^Lisbon trip planning/ })).toBeTruthy();
  });

  it('leaves room at the end for the bars over the list', async () => {
    await withQueries(<SearchView {...props({ bottomInset: 72 })} />);
    expect(StyleSheet.flatten(screen.getByTestId('chats-list').props.contentContainerStyle).paddingBottom).toBe(24 + 72);
  });
});
