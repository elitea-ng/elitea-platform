import { fireEvent, render, screen } from '@testing-library/react-native';

import { readHandoff } from '@/features/intents/intentHandoff';
import { MessageBarProvider, useMessageBarActions } from '@/features/messageBar/MessageBarProvider';
import { MessageBarView } from '@/features/messageBar/MessageBarView';

const mockPush = jest.fn();
jest.mock('expo-router', () => ({ router: { push: (...args: unknown[]) => mockPush(...args) } }));
jest.mock('react-native-safe-area-context', () => ({ useSafeAreaInsets: () => ({ top: 0, bottom: 34, left: 0, right: 0 }) }));
let mockUuid = 0;
jest.mock('expo-crypto', () => ({ randomUUID: () => `00000000-0000-4000-8000-${String(++mockUuid).padStart(12, '0')}` }));
jest.mock('@/features/speech/dictation', () => ({ canDictateOnDevice: () => true }));
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));
// The standard text size (the RN jest window reports font scale 2, an accessibility size).
jest.mock('react-native/Libraries/Utilities/useWindowDimensions', () => ({
  __esModule: true,
  default: () => ({ width: 393, height: 852, scale: 3, fontScale: 1 }),
}));

beforeEach(() => mockPush.mockClear());

describe('the Message bar at the standard text size', () => {
  it('has the plus, the field and dictate, each labelled and each calling its own handler', async () => {
    const a = { onMessage: jest.fn(), onPlus: jest.fn(), onDictate: jest.fn() };
    await render(<MessageBarView variant="accessory" {...a} />);
    await fireEvent.press(screen.getByRole('button', { name: 'Add a photo or file' }));
    await fireEvent.press(screen.getByRole('button', { name: 'Message' }));
    await fireEvent.press(screen.getByRole('button', { name: 'Dictate a message' }));
    expect(a.onPlus).toHaveBeenCalledTimes(1);
    expect(a.onMessage).toHaveBeenCalledTimes(1);
    expect(a.onDictate).toHaveBeenCalledTimes(1);
  });

  it('leaves out Dictate where the device cannot dictate on-device', async () => {
    await render(<MessageBarView variant="docked" onMessage={() => {}} onPlus={() => {}} onDictate={null} />);
    expect(screen.queryByRole('button', { name: 'Dictate a message' })).toBeNull();
    expect(screen.getByRole('button', { name: 'Add a photo or file' })).toBeTruthy();
  });

  it('the minimised accessory (inline) is the field alone, whatever the text size', async () => {
    await render(<MessageBarView variant="inline" onMessage={() => {}} onPlus={() => {}} onDictate={() => {}} />);
    expect(screen.getAllByRole('button')).toHaveLength(1);
  });
});

describe('the plus of the Message bar', () => {
  function Bar() {
    return <MessageBarView variant="docked" {...useMessageBarActions()} />;
  }

  it('offers Photo library and Files, and each opens New chat to pick one (the sheet lives above the bar)', async () => {
    await render(
      <MessageBarProvider>
        <Bar />
      </MessageBarProvider>,
    );
    expect(screen.queryByText('Photo library')).toBeNull();
    await fireEvent.press(screen.getByRole('button', { name: 'Add a photo or file' }));
    await fireEvent.press(await screen.findByRole('button', { name: 'Photo library' }));
    const call = mockPush.mock.calls[0][0] as { pathname: string; params: { intent: string } };
    expect(call.pathname).toBe('/new');
    expect(readHandoff(call.params.intent)?.then).toBe('photos');
    expect(screen.queryByText('Photo library')).toBeNull();

    await fireEvent.press(screen.getByRole('button', { name: 'Add a photo or file' }));
    await fireEvent.press(await screen.findByRole('button', { name: 'Files' }));
    const second = mockPush.mock.calls[1][0] as { params: { intent: string } };
    expect(readHandoff(second.params.intent)?.then).toBe('files');
  });

  it('dictate opens New chat with a hand-over that starts dictation', async () => {
    await render(
      <MessageBarProvider>
        <Bar />
      </MessageBarProvider>,
    );
    await fireEvent.press(screen.getByRole('button', { name: 'Dictate a message' }));
    const call = mockPush.mock.calls[0][0] as { params: { intent: string } };
    expect(readHandoff(call.params.intent)?.then).toBe('dictate');
  });

  it('in the design gallery a tap opens nothing', async () => {
    await render(
      <MessageBarProvider preview>
        <Bar />
      </MessageBarProvider>,
    );
    await fireEvent.press(screen.getByRole('button', { name: 'Message' }));
    await fireEvent.press(screen.getByRole('button', { name: 'Dictate a message' }));
    expect(mockPush).not.toHaveBeenCalled();
  });
});
