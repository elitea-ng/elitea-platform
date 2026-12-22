import { act, renderHook } from '@testing-library/react';
import type { KeyboardEvent } from 'react';
import { describe, expect, it, vi } from 'vitest';

import { useNewInputKeyDownHandler, useNewStartConversationInputKeyDownHandler } from './useInputKeyDownHandler.hooks';

function keyEvent(key: string, target: { value: string; selectionStart: number; selectionEnd: number }): KeyboardEvent<HTMLDivElement> {
  return { key, target } as unknown as KeyboardEvent<HTMLDivElement>;
}

describe('useNewInputKeyDownHandler', () => {
  it('starts hashtag processing on "#" and accumulates printable characters', () => {
    const { result } = renderHook(() => useNewInputKeyDownHandler());
    act(() => result.current.onKeyDown(keyEvent('#', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    expect(result.current.isProcessingSymbols).toBe(true);
    expect(result.current.query).toBe('#');

    act(() => result.current.onKeyDown(keyEvent('a', { value: '#a', selectionStart: 2, selectionEnd: 2 })));
    expect(result.current.query).toBe('#a');
  });

  it('resets hashtag processing when Backspace deletes the "#" itself', () => {
    const { result } = renderHook(() => useNewInputKeyDownHandler());
    act(() => result.current.onKeyDown(keyEvent('#', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    act(() => result.current.onKeyDown(keyEvent('Backspace', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    expect(result.current.isProcessingSymbols).toBe(false);
    expect(result.current.query).toBe('');
  });

  it('keeps a space inside a "#" or "@" query, because a name can hold one (issue 4079)', () => {
    const { result } = renderHook(() => useNewInputKeyDownHandler());
    const type = (text: string): void => {
      for (const key of text) act(() => result.current.onKeyDown(keyEvent(key, { value: text, selectionStart: 0, selectionEnd: 0 })));
    };
    type('#case conv');
    expect(result.current.isProcessingSymbols).toBe(true);
    expect(result.current.query).toBe('#case conv');
    type('  ');
    expect(result.current.isProcessingSymbols).toBe(false);
    type('@ana li');
    expect(result.current.atQuery).toBe('@ana li');
  });

  it('records the "#" anchor and ends the picker query on a space straight after it (#6774)', () => {
    const { result } = renderHook(() => useNewInputKeyDownHandler());
    act(() => result.current.onKeyDown(keyEvent('#', { value: 'see #', selectionStart: 4, selectionEnd: 4 })));
    expect(result.current.hashAnchorRef.current).toBe(4);
    act(() => result.current.onKeyDown(keyEvent(' ', { value: 'see # ', selectionStart: 6, selectionEnd: 6 })));
    expect(result.current.isProcessingSymbols).toBe(false);
    expect(result.current.query).toBe('');
    expect(result.current.hashAnchorRef.current).toBeNull();
  });

  it('records non-ASCII characters in the "#" and "@" queries (#6774)', () => {
    const { result } = renderHook(() => useNewInputKeyDownHandler());
    act(() => result.current.onKeyDown(keyEvent('#', { value: '#', selectionStart: 0, selectionEnd: 0 })));
    for (const key of ['П', 'р', 'é', '😀']) {
      act(() => result.current.onKeyDown(keyEvent(key, { value: '#', selectionStart: 1, selectionEnd: 1 })));
    }
    expect(result.current.query).toBe('#Прé😀');
    // Named keys are not characters.
    act(() => result.current.onKeyDown(keyEvent('ArrowLeft', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    act(() => result.current.onKeyDown(keyEvent('Process', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    expect(result.current.query).toBe('#Прé😀');

    act(() => result.current.stopProcessingSymbols());
    act(() => result.current.onKeyDown(keyEvent('@', { value: '@', selectionStart: 0, selectionEnd: 0 })));
    act(() => result.current.onKeyDown(keyEvent('Ж', { value: '@', selectionStart: 1, selectionEnd: 1 })));
    expect(result.current.atQuery).toBe('@Ж');
  });

  it('ends the "#" picker query on Enter so the message can be sent (#6774)', () => {
    const { result } = renderHook(() => useNewInputKeyDownHandler());
    act(() => result.current.onKeyDown(keyEvent('#', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    act(() => result.current.onKeyDown(keyEvent('Enter', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    expect(result.current.isProcessingSymbols).toBe(false);
  });

  it('starts @-mention processing on "@" and tracks the anchor position', () => {
    const { result } = renderHook(() => useNewInputKeyDownHandler());
    act(() => result.current.onKeyDown(keyEvent('@', { value: 'hi @', selectionStart: 4, selectionEnd: 4 })));
    expect(result.current.isProcessingAtSymbol).toBe(true);
    expect(result.current.atQuery).toBe('@');
    expect(result.current.atAnchorRef.current).toBe(4);
  });

  it('resets @-mention processing on a space', () => {
    const { result } = renderHook(() => useNewInputKeyDownHandler());
    act(() => result.current.onKeyDown(keyEvent('@', { value: '@', selectionStart: 1, selectionEnd: 1 })));
    act(() => result.current.onKeyDown(keyEvent(' ', { value: '@ ', selectionStart: 2, selectionEnd: 2 })));
    expect(result.current.isProcessingAtSymbol).toBe(false);
  });

  it('consumes the Escape that closes the "#" or "@" picker, and only that one (issue 3555)', () => {
    const { result } = renderHook(() => useNewInputKeyDownHandler());
    const escape = (preventDefault: () => void): KeyboardEvent<HTMLDivElement> =>
      ({ key: 'Escape', target: { value: '', selectionStart: 0, selectionEnd: 0 }, preventDefault }) as unknown as KeyboardEvent<HTMLDivElement>;

    act(() => result.current.onKeyDown(keyEvent('#', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    const closesHash = vi.fn();
    act(() => result.current.onKeyDown(escape(closesHash)));
    expect(result.current.isProcessingSymbols).toBe(false);
    expect(closesHash).toHaveBeenCalledOnce();

    act(() => result.current.onKeyDown(keyEvent('@', { value: '@', selectionStart: 1, selectionEnd: 1 })));
    const closesAt = vi.fn();
    act(() => result.current.onKeyDown(escape(closesAt)));
    expect(result.current.isProcessingAtSymbol).toBe(false);
    expect(closesAt).toHaveBeenCalledOnce();

    const idle = vi.fn();
    act(() => result.current.onKeyDown(escape(idle)));
    expect(idle).not.toHaveBeenCalled();
  });

  it('does nothing when disableHashtagDetection is set', () => {
    const { result } = renderHook(() => useNewInputKeyDownHandler({ disableHashtagDetection: true }));
    act(() => result.current.onKeyDown(keyEvent('#', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    expect(result.current.isProcessingSymbols).toBe(false);
  });

  it('stopProcessingSymbols/stopProcessingAtSymbol reset state on demand', () => {
    const { result } = renderHook(() => useNewInputKeyDownHandler());
    act(() => result.current.onKeyDown(keyEvent('#', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    act(() => result.current.stopProcessingSymbols());
    expect(result.current.isProcessingSymbols).toBe(false);

    act(() => result.current.onKeyDown(keyEvent('@', { value: '@', selectionStart: 1, selectionEnd: 1 })));
    act(() => result.current.stopProcessingAtSymbol());
    expect(result.current.isProcessingAtSymbol).toBe(false);
    expect(result.current.atAnchorRef.current).toBeNull();
  });
});

describe('useNewStartConversationInputKeyDownHandler', () => {
  it('starts and accumulates hashtag processing, resetting on empty query', () => {
    const { result } = renderHook(() => useNewStartConversationInputKeyDownHandler());
    act(() => result.current.onKeyDown(keyEvent('#', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    expect(result.current.isProcessingSymbols).toBe(true);

    act(() => result.current.onKeyDown(keyEvent('Backspace', { value: '#', selectionStart: 1, selectionEnd: 1 })));
    expect(result.current.query).toBe('');
    expect(result.current.isProcessingSymbols).toBe(false);
  });
});
