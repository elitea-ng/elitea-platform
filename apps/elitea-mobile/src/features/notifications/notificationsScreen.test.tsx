import { fireEvent, render, screen, within } from '@testing-library/react-native';
import { router } from 'expo-router';
import { Alert, StyleSheet } from 'react-native';

import { notificationsPage } from '@/api/__fixtures__/settings13';
import NotificationsScreen from '@/app/(app)/notifications';
import { __resetSessionForTests, setSession } from '@/state/session';
import { gid } from '@/test/ids';

jest.mock('expo-router', () => ({ router: { push: jest.fn() } }));
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

let mockRows: unknown[] = [];
const mockClear = jest.fn(async () => undefined);
const mockSeen = jest.fn(async (_project: string, _id: string) => true);
const mockDismiss = jest.fn(async (ids: string[]) => {
  mockRows = mockRows.filter((r) => !ids.includes((r as { id: string }).id));
  return true;
});
jest.mock('@/api/queries/notifications', () => {
  const actual = jest.requireActual('@/api/queries/notifications');
  return {
    ...actual,
    useNotifications: () => ({ isLoading: false, error: null, data: mockRows, refetch: jest.fn(), isRefetching: false }),
    useInvalidateNotifications: () => jest.fn(),
    useDismissNotification: () => mockDismiss,
    clearNotifications: () => mockClear(),
    markSeen: (project: string, id: string) => mockSeen(project, id),
  };
});
let mockContract = '1.3';
jest.mock('@/state/workspaceInfo', () => ({
  ...jest.requireActual('@/state/workspaceInfo'),
  useWorkspaceInfo: () => ({ origin: 'https://ai.example.com', discovery: { client_contract: mockContract } }),
}));

beforeEach(() => {
  __resetSessionForTests();
  setSession({ serverOrigin: 'https://ai.example.com', workspaceId: 'aaaaaaaaaaaa', projectId: gid(90503) });
  mockRows = [...notificationsPage.rows];
  mockContract = '1.3';
  jest.clearAllMocks();
});

it('filters the inbox by type', async () => {
  await render(<NotificationsScreen />);
  expect(screen.getAllByRole('tab').map((t) => t.props.accessibilityLabel)).toEqual(['All, 3', 'Agent finished, 1', 'Mentions, 1', 'Moderation approved, 1']);
  await fireEvent.press(screen.getByTestId('filter-chat_user_mentioned'));
  expect(screen.getByText('Bob Elitea mentioned you')).toBeTruthy();
  expect(screen.queryByTestId(`notification-${gid(10)}`)).toBeNull();
  expect(screen.getByTestId('filter-chat_user_mentioned').props.accessibilityState).toMatchObject({ selected: true });
});

it('dismisses a row through its screen-reader action (the same path as the swipe)', async () => {
  const view = await render(<NotificationsScreen />);
  const row = within(screen.getByTestId(`notification-${gid(10)}`)).getByLabelText(/^Agent finished, /);
  expect(row.props.accessibilityActions).toEqual([{ name: 'delete', label: 'Dismiss' }]);
  await fireEvent(row, 'accessibilityAction', { nativeEvent: { actionName: 'delete' } });
  expect(mockDismiss).toHaveBeenCalledWith([gid(10)]);
  await view.rerender(<NotificationsScreen />);
  expect(screen.queryByTestId(`notification-${gid(10)}`)).toBeNull();
});

const row = (id: number, event_type: string, meta: object, is_seen = false) => ({ id: gid(id), is_seen, project_id: gid(90503), scope: 'project', user_id: gid(2), meta, event_type, created_at: '2026-12-29T10:00:00Z', updated_at: '2026-12-29T10:00:00Z' });

it('a finished run opens its conversation and is marked as read', async () => {
  mockRows = [row(41, 'run_finished', { outcome: 'completed', conversation_uuid: gid(700), project_id: gid(90503) })];
  await render(<NotificationsScreen />);
  await fireEvent.press(screen.getByRole('link', { name: /^Run finished, The answer is in the chat\., .*, unread$/ }));
  expect(mockSeen).toHaveBeenCalledWith(gid(90503), gid(41));
  expect(router.push).toHaveBeenCalledWith({ pathname: '/c/[id]', params: { id: gid(700) } });
});

it('a tap on an unread row that leads nowhere marks it as read; a read one does nothing', async () => {
  mockRows = [row(42, 'moderation_approved', { message: 'Approved' }), row(43, 'agent_finished', {}, true)];
  await render(<NotificationsScreen />);
  await fireEvent.press(screen.getByRole('button', { name: /^Moderation approved, Approved, .*, unread$/ }));
  expect(mockSeen).toHaveBeenCalledTimes(1);
  expect(mockSeen).toHaveBeenCalledWith(gid(90503), gid(42));
  expect(router.push).not.toHaveBeenCalled();
  expect(screen.queryByRole('button', { name: /^Agent finished/ })).toBeNull();
});

it('the Dismiss action sits on the element a screen reader focuses, linked or not', async () => {
  await render(<NotificationsScreen />);
  // VoiceOver/TalkBack offer only the focused accessibility element's custom actions, so the
  // action must be on the accessible row itself, not on a non-accessible wrapper around it.
  const plain = within(screen.getByTestId(`notification-${gid(10)}`)).getByLabelText(/^Agent finished, /);
  expect(plain.props.accessible).toBe(true);
  expect(plain.props.accessibilityActions).toEqual([{ name: 'delete', label: 'Dismiss' }]);
  const link = screen.getByRole('link');
  expect(link.props.accessibilityActions).toEqual([{ name: 'delete', label: 'Dismiss' }]);
  await fireEvent(link, 'accessibilityAction', { nativeEvent: { actionName: 'delete' } });
  expect(mockDismiss).toHaveBeenCalledWith([gid(9)]);
});

it('a server before client mockContract 1.3 offers no mockDismiss', async () => {
  mockContract = '1.2';
  await render(<NotificationsScreen />);
  expect(within(screen.getByTestId(`notification-${gid(10)}`)).getByLabelText(/^Agent finished, /).props.accessibilityActions).toBeUndefined();
  expect(screen.getByRole('link').props.accessibilityActions).toBeUndefined();
});

it('falls back to All when the last row of the chosen type is dismissed', async () => {
  const view = await render(<NotificationsScreen />);
  await fireEvent.press(screen.getByTestId('filter-chat_user_mentioned'));
  await fireEvent(screen.getByRole('link'), 'accessibilityAction', { nativeEvent: { actionName: 'delete' } });
  await view.rerender(<NotificationsScreen />);
  expect(screen.getByTestId(`notification-${gid(10)}`)).toBeTruthy();
  expect(screen.getByTestId('filter-all').props.accessibilityState).toMatchObject({ selected: true });
});

it('the chip bar keeps its own height instead of growing into the list (a horizontal ScrollView grows by default)', async () => {
  await render(<NotificationsScreen />);
  const bar = screen.getByTestId('notification-filters');
  expect(StyleSheet.flatten(bar.props.style)).toMatchObject({ flexGrow: 0 });
});

it('reads each row as title, detail, age and unread, and offers Mark all as read while anything is unread', async () => {
  await render(<NotificationsScreen />);
  expect(screen.getByLabelText(/^Moderation approved, Your project request was approved, .*, unread$/)).toBeTruthy();
  expect(screen.getByRole('link').props.accessibilityLabel).toMatch(/^Bob Elitea mentioned you, .*, unread$/);
  expect(screen.getByRole('button', { name: 'Mark all as read' })).toBeTruthy();
});

it('with nothing unread there is no Mark all action, and the rows are grouped by day', async () => {
  mockRows = mockRows.map((r) => ({ ...(r as object), is_seen: true }));
  await render(<NotificationsScreen />);
  expect(screen.queryByText('Mark all as read')).toBeNull();
  expect(screen.getAllByRole('header', { name: /^(TODAY|YESTERDAY|PREVIOUS 7 DAYS|EARLIER)$/ })[0]).toBeTruthy();
});

it('an empty inbox says you are all caught up', async () => {
  mockRows = [];
  await render(<NotificationsScreen />);
  expect(screen.getByText("You're all caught up")).toBeTruthy();
});

// The RN jest window reports font scale 2, an accessibility size: the row layout switch is on.
it('at accessibility sizes a row stacks: symbol, age and chevron on top, then the full-width title (S2)', async () => {
  await render(<NotificationsScreen />);
  const body = screen.getByTestId(`notification-${gid(10)}-body`);
  expect(StyleSheet.flatten(body.props.style).flexDirection).not.toBe('row');
  const [top, title] = body.children as unknown as { props: { style?: object; children?: unknown } }[];
  expect(StyleSheet.flatten(top.props.style)).toMatchObject({ flexDirection: 'row' });
  // The title is a line of its own, not a column beside the age.
  expect(within(screen.getByTestId(`notification-${gid(10)}-body`)).getByText('Agent finished')).toBe(title);
});

it('renders a platform notification that names no project (client contract 1.75, issue 2485)', async () => {
  mockRows = [
    {
      id: gid(31), is_seen: false, project_id: null, scope: 'platform', user_id: gid(2),
      meta: { message: 'Your token ci-deploy-key expires tomorrow.' }, event_type: 'personal_access_token_expiring',
      created_at: '2026-12-06T09:00:00Z', updated_at: null,
    },
  ];
  await render(<NotificationsScreen />);
  const row = within(screen.getByTestId(`notification-${gid(31)}`)).getByLabelText(/^Personal access token expiring, /);
  expect(row.props.accessibilityLabel).toContain('Your token ci-deploy-key expires tomorrow.');
});

const signal = (n: number, over: Record<string, unknown> = {}) => ({
  id: gid(n), is_seen: false, project_id: null, scope: 'platform', user_id: gid(2), event_type: 'security_signal',
  meta: { kind: 'signal', signal_id: `s${n}`, signal_type: 'platform.chain_broken', severity: 'critical', scope: 'central', message: 'Critical security signal platform.chain_broken on the platform.' },
  created_at: `2026-12-06T09:${String(n).padStart(2, '0')}:00Z`, updated_at: null, ...over,
});

it('folds equal security signals into one row in plain words, and dismisses them together', async () => {
  mockRows = [signal(43), signal(42), signal(41, { is_seen: true })];
  await render(<NotificationsScreen />);
  // The read one keeps a row of its own: a read group never hides an unread notification.
  const unread = within(screen.getByTestId(`notification-${gid(43)}`)).getByLabelText(/^Audit chain check failed, 2 times, Critical security signal, .*, unread$/);
  expect(screen.queryByTestId(`notification-${gid(42)}`)).toBeNull();
  expect(screen.getByTestId(`notification-${gid(41)}`)).toBeTruthy();
  expect(screen.queryByText(/chain_broken/)).toBeNull();
  await fireEvent(unread, 'accessibilityAction', { nativeEvent: { actionName: 'delete' } });
  expect(mockDismiss).toHaveBeenCalledWith([gid(43), gid(42)]);
});

it('clears everything only after the question is answered', async () => {
  const alert = jest.spyOn(Alert, 'alert').mockImplementation(() => undefined);
  await render(<NotificationsScreen />);
  await fireEvent.press(screen.getByRole('button', { name: 'Clear all' }));
  expect(mockClear).not.toHaveBeenCalled();
  alert.mock.calls[0]?.[2]?.find((b) => b.text === 'Clear all')?.onPress?.();
  expect(mockClear).toHaveBeenCalledTimes(1);
  alert.mockRestore();
});
