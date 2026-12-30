import { Text } from 'react-native';
import { fireEvent, render, screen } from '@testing-library/react-native';

import { DockedMessageBar, WithMessageBar } from '@/features/messageBar/DockedMessageBar';
import { MessageBarProvider, useMessageBarActions } from '@/features/messageBar/MessageBarProvider';
import { MessageBarView } from '@/features/messageBar/MessageBarView';
import { readHandoff } from '@/features/intents/intentHandoff';

const mockPush = jest.fn();
jest.mock('expo-router', () => ({ router: { push: (...args: unknown[]) => mockPush(...args) } }));
jest.mock('react-native-safe-area-context', () => ({ useSafeAreaInsets: () => ({ top: 0, bottom: 34, left: 0, right: 0 }) }));
// Dictation is offered on this device.
let mockUuid = 0;
jest.mock('expo-crypto', () => ({ randomUUID: () => `00000000-0000-4000-8000-${String(++mockUuid).padStart(12, '0')}` }));
jest.mock('@/features/speech/dictation', () => ({ canDictateOnDevice: () => true }));
let mockAccessory = false;
jest.mock('@/ui', () => ({ ...jest.requireActual<object>('@/ui'), bottomAccessoryAvailable: () => mockAccessory }));
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));

const actions = () => ({ onMessage: jest.fn(), onPlus: jest.fn(), onDictate: jest.fn() });

beforeEach(() => {
  mockPush.mockClear();
  mockAccessory = false;
});

describe('the Message bar (the jest window has font scale 2, an accessibility size)', () => {
  it('at accessibility sizes keeps only the field, which opens New chat; every control has a label', async () => {
    const a = actions();
    await render(<MessageBarView variant="accessory" {...a} />);
    const field = screen.getByRole('button', { name: 'Message' });
    expect(field.props.accessibilityHint).toBe('Opens a new chat with the keyboard ready');
    expect(screen.queryByRole('button', { name: 'Add a photo or file' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Dictate a message' })).toBeNull();
    await fireEvent.press(field);
    expect(a.onMessage).toHaveBeenCalledTimes(1);
  });

  it('the minimised accessory (inline) is the field alone', async () => {
    await render(<MessageBarView variant="inline" {...actions()} />);
    expect(screen.getByRole('button', { name: 'Message' })).toBeTruthy();
    expect(screen.getAllByRole('button')).toHaveLength(1);
  });
});

describe('the docked Message bar (iOS before 26, Android)', () => {
  it('is drawn above the tab bar, with its own bottom inset, and opens New chat', async () => {
    await render(
      <MessageBarProvider>
        <DockedMessageBar />
      </MessageBarProvider>,
    );
    expect(screen.getByTestId('message-bar-docked')).toBeTruthy();
    await fireEvent.press(screen.getByRole('button', { name: 'Message' }));
    expect(mockPush).toHaveBeenCalledWith('/new');
  });

  it('draws nothing where the tab bar has the accessory (iOS 26)', async () => {
    mockAccessory = true;
    await render(
      <MessageBarProvider>
        <DockedMessageBar />
      </MessageBarProvider>,
    );
    expect(screen.queryByTestId('message-bar-docked')).toBeNull();
  });
});

describe('a tab with the Message bar', () => {
  it('does not wrap its content where the tab bar has the accessory (iOS 26)', async () => {
    mockAccessory = true;
    await render(<WithMessageBar><Text testID="content">Chats</Text></WithMessageBar>);
    expect(screen.toJSON()).toMatchObject({ props: { testID: 'content' } });
  });
});

describe('the Message bar provider', () => {
  it('opens New chat to dictate, with a hand-over that says so once', async () => {
    let dictate: (() => void) | null = null;
    const Probe = () => {
      dictate = useMessageBarActions().onDictate;
      return null;
    };
    await render(
      <MessageBarProvider>
        <Probe />
      </MessageBarProvider>,
    );
    expect(dictate).not.toBeNull();
    (dictate as unknown as () => void)();
    const call = mockPush.mock.calls[0][0] as { pathname: string; params: { intent: string } };
    expect(call.pathname).toBe('/new');
    expect(readHandoff(call.params.intent)?.then).toBe('dictate');
  });
});
