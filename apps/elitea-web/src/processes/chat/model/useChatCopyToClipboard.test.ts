import { renderHook } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { useChatCopyToClipboard } from './useChatCopyToClipboard';
import type { CopyableChatMessage } from './useChatCopyToClipboard';

const HISTORY: readonly CopyableChatMessage[] = [
  { id: '00000001-0000-4000-8001-000000000000', content: 'plain text' },
  { id: '00000002-0000-4000-8001-000000000000', message_items: [{ content: 'first' }, { item_details: { content: 'second' } }, { content: '' }] },
  { id: '00000003-0000-4000-8001-000000000000', exception: { message: 'boom' } },
  { id: '00000004-0000-4000-8001-000000000000' },
  { id: '00000005-0000-4000-8001-000000000000', message_items: [{ content: '', item_details: { content: 'fallback text' } }] },
];

describe('useChatCopyToClipboard', () => {
  afterEach(() => {
    Object.defineProperty(navigator, 'clipboard', { value: undefined, configurable: true });
  });

  it('copies plain content and resolves true', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });

    const { result } = renderHook(() => useChatCopyToClipboard(HISTORY));
    await expect(result.current('00000001-0000-4000-8001-000000000000')).resolves.toBe(true);
    expect(writeText).toHaveBeenCalledWith('plain text');
  });

  it('joins message_items content, skipping empties', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });

    const { result } = renderHook(() => useChatCopyToClipboard(HISTORY));
    await result.current('00000002-0000-4000-8001-000000000000');
    expect(writeText).toHaveBeenCalledWith('first\nsecond');
  });

  it('stringifies the exception when present', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });

    const { result } = renderHook(() => useChatCopyToClipboard(HISTORY));
    await result.current('00000003-0000-4000-8001-000000000000');
    expect(writeText).toHaveBeenCalledWith(JSON.stringify({ message: 'boom' }));
  });

  it('resolves false when the message id is not found', async () => {
    const { result } = renderHook(() => useChatCopyToClipboard(HISTORY));
    await expect(result.current('00000999-0000-4000-8001-000000000000')).resolves.toBe(false);
  });

  it('resolves false for a message with no content/exception/message_items', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });

    const { result } = renderHook(() => useChatCopyToClipboard(HISTORY));
    await expect(result.current('00000004-0000-4000-8001-000000000000')).resolves.toBe(true);
    expect(writeText).toHaveBeenCalledWith('');
  });

  it('resolves false when chatHistory is undefined', async () => {
    const { result } = renderHook(() => useChatCopyToClipboard(undefined));
    await expect(result.current('00000001-0000-4000-8001-000000000000')).resolves.toBe(false);
  });

  it('falls back to item_details.content when item.content is an empty string', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });

    const { result } = renderHook(() => useChatCopyToClipboard(HISTORY));
    await result.current('00000005-0000-4000-8001-000000000000');
    expect(writeText).toHaveBeenCalledWith('fallback text');
  });
});
