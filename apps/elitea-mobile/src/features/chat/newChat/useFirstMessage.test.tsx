import { renderHook, waitFor } from '@testing-library/react-native';

import { useFirstMessage } from '@/features/chat/newChat/useFirstMessage';
import { handOff, handOffFirstMessage } from '@/features/intents/intentHandoff';

let mockUuid = 0;
jest.mock('expo-crypto', () => ({ randomUUID: () => `00000000-0000-4000-8000-${String(++mockUuid).padStart(12, '0')}` }));

it('waits until the conversation can answer, then sends the text once', async () => {
  const intent = handOffFirstMessage('hello');
  const send = jest.fn(async () => null);
  const onRefused = jest.fn();
  const { rerender } = await renderHook((ready: boolean) => useFirstMessage({ intent, ready, send, onRefused }), { initialProps: false });
  expect(send).not.toHaveBeenCalled();
  await rerender(true);
  await waitFor(() => expect(send).toHaveBeenCalledWith('hello'));
  await rerender(true);
  await rerender(false);
  await rerender(true);
  expect(send).toHaveBeenCalledTimes(1);
  expect(onRefused).not.toHaveBeenCalled();
});

it('a second screen over the same hand-over sends nothing', async () => {
  const intent = handOffFirstMessage('hello');
  const send = jest.fn(async () => null);
  await renderHook(() => useFirstMessage({ intent, ready: true, send, onRefused: jest.fn() }));
  await renderHook(() => useFirstMessage({ intent, ready: true, send, onRefused: jest.fn() }));
  await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
});

it('a refusal gives the text back, and a failed call does too', async () => {
  const refused = jest.fn();
  await renderHook(() => useFirstMessage({ intent: handOffFirstMessage('one'), ready: true, send: async () => 'No.', onRefused: refused }));
  await waitFor(() => expect(refused).toHaveBeenCalledWith('one', 'No.'));
  const failed = jest.fn();
  await renderHook(() =>
    useFirstMessage({ intent: handOffFirstMessage('two'), ready: true, send: () => Promise.reject(new Error('x')), onRefused: failed }),
  );
  await waitFor(() => expect(failed).toHaveBeenCalledWith('two', "Couldn't send your message. Try again."));
});

it('a hand-over without a first message (Siri, a link, no intent) sends nothing', async () => {
  const send = jest.fn(async () => null);
  await renderHook(() => useFirstMessage({ intent: handOff({ agent: null, prefill: 'typed' }), ready: true, send, onRefused: jest.fn() }));
  await renderHook(() => useFirstMessage({ intent: undefined, ready: true, send, onRefused: jest.fn() }));
  await new Promise((resolve) => setTimeout(resolve, 20));
  expect(send).not.toHaveBeenCalled();
});
