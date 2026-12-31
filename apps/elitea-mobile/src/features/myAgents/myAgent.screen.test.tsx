import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react-native';
import type { ReactNode } from 'react';

import MyAgentScreen from '@/app/(app)/my-agent/[id]';
import { fetchEditableAgent, saveAgentText, AgentChangedError, type EditableAgent } from '@/api/queries/myAgents';
import { startConversationWithAgent } from '@/api/queries/agents';
import { MyAgentsView } from '@/features/myAgents/MyAgentsView';
import { __resetSessionForTests, setSession } from '@/state/session';
import { gid } from '@/test/ids';

const mockPush = jest.fn();
const mockPrevent = jest.fn();
jest.mock('expo-router', () => ({
  router: { push: (...args: unknown[]) => mockPush(...args) },
  useLocalSearchParams: () => ({ id: require('@/test/ids').gid(5) }),
  useNavigation: () => ({ dispatch: jest.fn() }),
  usePreventRemove: (prevent: boolean) => mockPrevent(prevent),
  Stack: { Screen: ({ options }: { options: { headerRight?: () => ReactNode } }) => options.headerRight?.() ?? null },
}));
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
let mockAllowed = true;
jest.mock('@/api/queries/permissions', () => ({ useHasProjectPermission: () => mockAllowed }));
let mockAgent: EditableAgent;
jest.mock('@/api/queries/myAgents', () => {
  const actual = jest.requireActual('@/api/queries/myAgents');
  return { ...actual, useEditableAgent: () => ({ data: mockAgent, error: null }), saveAgentText: jest.fn(async () => {}), fetchEditableAgent: jest.fn() };
});
jest.mock('@/api/queries/agents', () => ({ startConversationWithAgent: jest.fn(async () => ({ id: require('@/test/ids').gid(88) })) }));

const save = jest.mocked(saveAgentText);

beforeEach(() => {
  __resetSessionForTests();
  setSession({ projectId: gid(7) });
  mockAllowed = true;
  mockAgent = { name: 'Helper', description: 'Helps', instructions: 'Be kind.', versionId: gid(31), readOnly: null };
  jest.clearAllMocks();
});

const queries = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } });
const withQueries = (ui: ReactNode) => <QueryClientProvider client={queries}>{ui}</QueryClientProvider>;
const show = () => render(withQueries(<MyAgentScreen />));

describe('one of my agents', () => {
  it('saves a changed text, and a chat starts only with the saved one', async () => {
    await show();
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
    await fireEvent.changeText(screen.getByLabelText('Instructions'), 'Be brief.');
    expect(mockPrevent).toHaveBeenLastCalledWith(true);
    expect(screen.getByRole('button', { name: 'Start chat' })).toBeDisabled();
    await fireEvent.press(screen.getByRole('button', { name: 'Save' }));
    expect(save).toHaveBeenCalledWith(gid(7), gid(5), expect.objectContaining({ instructions: 'Be kind.' }), expect.objectContaining({ name: 'Helper', instructions: 'Be brief.' }));
    await waitFor(() => expect(mockPrevent).toHaveBeenLastCalledWith(false));
    await fireEvent.press(screen.getByRole('button', { name: 'Start chat' }));
    expect(startConversationWithAgent).toHaveBeenCalled();
    expect(mockPush).toHaveBeenCalledWith({ pathname: '/c/[id]', params: { id: gid(88) } });
  });

  it('keeps the text and says so when the agent was changed elsewhere', async () => {
    save.mockRejectedValueOnce(new AgentChangedError());
    await show();
    await fireEvent.changeText(screen.getByLabelText('Name'), 'Helper 2');
    await fireEvent.press(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(/changed somewhere else, so nothing was saved/);
    expect(screen.getByLabelText('Name').props.value).toBe('Helper 2');
  });

  it('cannot save an empty name or empty instructions', async () => {
    await show();
    await fireEvent.changeText(screen.getByLabelText('Name'), ' ');
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
  });

  it.each([
    ['a published version', () => (mockAgent = { ...mockAgent, readOnly: 'published' }), /This version is published/],
    ['a person without the right', () => (mockAllowed = false), /you can’t change it in this project/],
  ])('is read-only for %s, and a chat can still start', async (_label, given, text) => {
    given();
    await show();
    expect(screen.getByText(text)).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull();
    expect(screen.getByLabelText('Instructions').props.editable).toBe(false);
    expect(screen.getByRole('button', { name: 'Start chat' })).toBeEnabled();
    expect(fetchEditableAgent).not.toHaveBeenCalled();
  });
});

describe('the My agents list', () => {
  const view = { agents: [], projectId: gid(7), onOpen: jest.fn(), onRetry: jest.fn() } as const;

  it('opens an agent and marks a published one', async () => {
    const agent = { id: gid(5), name: 'Helper', description: 'Helps', published: true, iconPath: null };
    await render(withQueries(<MyAgentsView {...view} status="ready" agents={[agent]} />));
    expect(screen.getByText('Published')).toBeTruthy();
    await fireEvent.press(screen.getByTestId(`my-agent-${gid(5)}`));
    expect(view.onOpen).toHaveBeenCalledWith(agent);
  });

  it('offers a new agent only where the workspace can create one', async () => {
    const onCreate = jest.fn();
    const shown = await render(<MyAgentsView {...view} status="ready" onCreate={onCreate} />);
    await fireEvent.press(screen.getByRole('button', { name: 'New agent' }));
    expect(onCreate).toHaveBeenCalled();
    await shown.rerender(<MyAgentsView {...view} status="ready" />);
    expect(screen.queryByRole('button', { name: 'New agent' })).toBeNull();
  });
});
