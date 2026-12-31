import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, fireEvent, render, screen } from '@testing-library/react-native';
import type { ReactElement } from 'react';

import SearchScreen from '@/app/(app)/(tabs)/search/index';
import { SAMPLE_PUBLIC_AGENTS } from '@/features/designGallery/secondaryFixtures';
import { gid } from '@/test/ids';

const mockPush = jest.fn();
let mockHeader: Record<string, any> = {};
jest.mock('expo-router', () => ({
  useIsFocused: () => true,
  router: { push: (...args: unknown[]) => mockPush(...args) },
  Stack: {
    Screen: ({ options }: { options: Record<string, unknown> }) => {
      mockHeader = options;
      return null;
    },
  },
}));
const mockSearch = jest.fn();
jest.mock('@/features/search/useGlobalSearch', () => ({ useGlobalSearch: (args: unknown) => mockSearch(args) }));
jest.mock('@/features/projects/useProjectSelection', () => ({ useProjectSelection: () => ({ projectId: require('@/test/ids').gid(90502), noProject: false }) }));
jest.mock('@/features/chats/useChatRowActions', () => ({ useChatRowActions: () => ({ actions: null, hidden: new Set(), forkingId: null, toast: null }) }));
jest.mock('@/features/workspaces/WorkspacePill', () => ({ WorkspacePill: () => null }));
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));

const withQueries = (ui: ReactElement) => render(<QueryClientProvider client={new QueryClient()}>{ui}</QueryClientProvider>);
async function type(text: string) {
  await act(async () => mockHeader.headerSearchBarOptions.onChangeText({ nativeEvent: { text } }));
}

beforeEach(() => {
  mockPush.mockClear();
  mockSearch.mockReset();
  mockSearch.mockReturnValue({ chats: [], agents: [], agentStatus: 'idle', retryAgents: jest.fn() });
});

describe('the Search tab', () => {
  it('has one search field over chats and agents, and asks the search for what is typed', async () => {
    await withQueries(<SearchScreen />);
    expect(mockHeader.headerSearchBarOptions.placeholder).toBe('Search chats and agents');
    expect(screen.getByRole('header', { name: 'Search chats and agents' })).toBeTruthy();
    expect(mockSearch).toHaveBeenLastCalledWith(expect.objectContaining({ query: '' }));
    await type('lisbon');
    expect(mockSearch).toHaveBeenLastCalledWith(expect.objectContaining({ query: 'lisbon', projectId: gid(90502) }));
  });

  it('opens a found chat on its own screen and a found agent as its sheet', async () => {
    mockSearch.mockReturnValue({
      chats: [{ id: gid(7), name: 'Lisbon trip', updated_at: '2026-12-28T10:00:00Z', age: '1d' }],
      agents: SAMPLE_PUBLIC_AGENTS.slice(0, 1),
      agentStatus: 'ready',
      retryAgents: jest.fn(),
    });
    await withQueries(<SearchScreen />);
    await type('lisbon');
    await fireEvent.press(screen.getByRole('button', { name: /^Lisbon trip/ }));
    expect(mockPush).toHaveBeenLastCalledWith({ pathname: '/c/[id]', params: { id: String(gid(7)) } });
    await fireEvent.press(screen.getByTestId(`search-agent-${SAMPLE_PUBLIC_AGENTS[0].id}`));
    expect(mockPush).toHaveBeenLastCalledWith({ pathname: '/discover/[id]', params: { id: String(SAMPLE_PUBLIC_AGENTS[0].id) } });
  });
});
